package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lasseh/taillight/internal/ldap"
	"github.com/lasseh/taillight/internal/model"
	oidcauth "github.com/lasseh/taillight/internal/oidc"
)

// Values of users.auth_source.
const (
	SourceLocal = "local"
	SourceLDAP  = "ldap"
	SourceOIDC  = "oidc"
)

// IsExternalSource reports whether an auth source is managed outside
// taillight (LDAP directory or OIDC provider) and therefore carries no local
// password.
func IsExternalSource(source string) bool {
	return source == SourceLDAP || source == SourceOIDC
}

// directoryTimeout bounds one directory login. It sits well inside the login
// route's 30s timeout, so when the directory stops answering, the fallback to
// the local table still runs on a live request context. Tests shorten it.
var directoryTimeout = 10 * time.Second

// Login errors. Every password denial is a *DeniedError, which matches
// ErrInvalidCredentials, so a caller can log the reason and send the client
// one indistinguishable message. ErrInactive marks a disabled OIDC account.
var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrInactive           = errors.New("inactive account")
)

// DeniedError is a refused password login. Reason is for the log only.
type DeniedError struct {
	Reason     string
	AuthSource string // set when a local login hit an externally managed user
}

func (e *DeniedError) Error() string { return "login denied: " + e.Reason }

// ErrDirectoryDown reports that the LDAP directory could not be asked.
var ErrDirectoryDown = errors.New("login directory is not answering")

// Unwrap makes errors.Is(err, ErrInvalidCredentials) hold.
func (e *DeniedError) Unwrap() error { return ErrInvalidCredentials }

// ReasonUnknownUser is the DeniedError reason when no account has the typed
// name. That name can be a password typed in the wrong field, so callers must
// not log it.
const ReasonUnknownUser = "unknown user"

func denied(reason string) error { return &DeniedError{Reason: reason} }

// LoginStore is the user lookup and provisioning surface login resolution
// needs.
type LoginStore interface {
	GetUserByUsername(ctx context.Context, username string) (model.User, error)
	UpsertLDAPUser(ctx context.Context, username, email string, isAdmin bool) (model.User, error)
	UpsertOIDCUser(ctx context.Context, issuer, subject, username, email string, isAdmin bool) (model.User, error)
	// RevokeLDAPUser clears the admin flag and ends the sessions of the
	// LDAP-sourced user with this username, if there is one.
	RevokeLDAPUser(ctx context.Context, username string) error
}

// Login turns credentials into a user. It owns the account linking policy:
//
//   - LDAP users are matched by username. A successful directory login takes
//     over any existing row with that username, local or OIDC, and syncs its
//     email and admin flag from the directory. Taking over a row that was not
//     already LDAP's ends its sessions and API keys and clears its local
//     password and OIDC link, since its previous holder may be someone else.
//   - A directory that refuses a user after its password bind (no mapped
//     group) clears the admin flag and ends the sessions of that user's LDAP
//     row. No other denial changes state, because those need no password.
//   - OIDC users are matched by (issuer, subject) only and are never linked
//     to an existing account; a taken username gets a numeric suffix.
//   - Local password login is refused for LDAP and OIDC rows.
//   - An inactive account is refused whatever its source.
type Login struct {
	store LoginStore
	ldap  ldap.Authenticator // nil when LDAP is disabled.
}

// NewLogin returns a Login. dir may be nil when LDAP is disabled.
func NewLogin(store LoginStore, dir ldap.Authenticator) *Login {
	return &Login{store: store, ldap: dir}
}

// Password resolves a username and password: the LDAP directory first when
// configured, then the local users table. A directory that does not know the
// user, that is unreachable, or that does not answer within directoryTimeout
// falls through to local login; a directory
// that rejects the password or the user's groups does not. It returns a
// *DeniedError for a denial and any other error for an infrastructure
// failure. A denial that only means the user has no local account, because the
// directory could not be asked, also matches ErrDirectoryDown. logger receives
// the directory outage that triggers the fallback.
func (l *Login) Password(ctx context.Context, logger *slog.Logger, username, password string) (model.User, error) {
	user, ok, err := l.directory(ctx, logger, username, password)
	down := errors.Is(err, ErrDirectoryDown)
	if err != nil && !down {
		return model.User{}, err
	}
	if !ok {
		user, err = l.local(ctx, username, password)
		// The same answer for every denial, so that an outage does not show
		// which usernames exist.
		if _, denied := errors.AsType[*DeniedError](err); denied && down {
			return model.User{}, fmt.Errorf("%w: %w", ErrDirectoryDown, err)
		}
		if err != nil {
			return model.User{}, err
		}
	}
	if !user.IsActive {
		if ok {
			// A directory login ran no bcrypt. Run the comparison the
			// directory denials run, so a correct password for a disabled
			// account differs from a wrong one only by the upsert's
			// database round trips.
			DummyCheckPassword(password)
		}
		return model.User{}, denied("inactive account")
	}
	return user, nil
}

// directory tries LDAP. ok is false when login should fall through to the
// local table, with ErrDirectoryDown if that is because of an outage.
func (l *Login) directory(ctx context.Context, logger *slog.Logger, username, password string) (user model.User, ok bool, err error) {
	if l.ldap == nil {
		return model.User{}, false, nil
	}
	dirCtx, cancel := context.WithTimeout(ctx, directoryTimeout)
	result, err := l.ldap.Authenticate(dirCtx, username, password)
	cancel()
	switch {
	case err == nil:
		user, err := l.store.UpsertLDAPUser(ctx, result.Username, result.Email, result.IsAdmin)
		if err != nil {
			return model.User{}, false, fmt.Errorf("upsert ldap user: %w", err)
		}
		return user, true, nil
	case errors.Is(err, ldap.ErrUserNotFound):
		return model.User{}, false, nil
	case errors.Is(err, ldap.ErrNotAuthorized):
		// Both directory denials run the bcrypt work the local check runs,
		// so response time matches an unknown username. A correct password
		// here still costs the revoke's database round trips more than a
		// wrong one.
		DummyCheckPassword(password)
		// The directory returns this only after the user's password bind
		// succeeded, so the caller knows the password and the directory has
		// withdrawn the user. ErrUserNotFound and ErrInvalidPassword need no
		// password, so they must never revoke anything.
		if err := l.store.RevokeLDAPUser(ctx, username); err != nil {
			return model.User{}, false, fmt.Errorf("revoke ldap user: %w", err)
		}
		return model.User{}, false, denied("LDAP user not in any authorized group")
	case errors.Is(err, ldap.ErrInvalidPassword):
		DummyCheckPassword(password)
		return model.User{}, false, denied("LDAP wrong password")
	default:
		// Without the username: nobody has checked that it is one.
		logger.Error("login: LDAP error, falling back to local auth", "err", err)
		return model.User{}, false, ErrDirectoryDown
	}
}

// local checks the password against the users table. It runs bcrypt on every
// path, including unknown and externally managed users, so response time does
// not reveal which usernames exist.
func (l *Login) local(ctx context.Context, username, password string) (model.User, error) {
	user, err := l.store.GetUserByUsername(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		DummyCheckPassword(password)
		return model.User{}, denied(ReasonUnknownUser)
	}
	if err != nil {
		return model.User{}, fmt.Errorf("get user failed: %w", err)
	}
	if IsExternalSource(user.AuthSource) {
		DummyCheckPassword(password)
		return model.User{}, &DeniedError{Reason: "external-auth user attempted local auth", AuthSource: user.AuthSource}
	}
	if err := CheckPassword(password, user.PasswordHash); err != nil {
		return model.User{}, denied("wrong password")
	}
	return user, nil
}

// OIDC returns the user for an identity the provider has verified,
// provisioning it on first login. It returns an error wrapping ErrInactive
// for a disabled account and any other error for a store failure.
func (l *Login) OIDC(ctx context.Context, ident oidcauth.Identity) (model.User, error) {
	user, err := l.store.UpsertOIDCUser(ctx, ident.Issuer, ident.Subject, ident.Username, ident.Email, ident.IsAdmin)
	if err != nil {
		return model.User{}, fmt.Errorf("upsert oidc user: %w", err)
	}
	if !user.IsActive {
		return model.User{}, ErrInactive
	}
	return user, nil
}
