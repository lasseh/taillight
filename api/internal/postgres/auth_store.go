package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lasseh/taillight/internal/model"
)

const touchBufferSize = 256

// ErrHolderChanged is returned by CreateSession, CreateAPIKey and
// ChangePassword when the account is no longer as the caller read it when the
// request was authenticated: an LDAP login took the row over (see
// endPriorAccess), the password was reset, or the account was deactivated. The
// row lock they take orders them against that change, so whichever commits
// first, the previous access ends.
var ErrHolderChanged = errors.New("account changed since the request was authenticated")

type touchOp struct {
	query string
	arg   any
}

// AuthStore provides query methods for auth-related tables.
type AuthStore struct {
	pool     *pgxpool.Pool
	touchCh  chan touchOp
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewAuthStore creates a new AuthStore and starts the background touch worker.
func NewAuthStore(pool *pgxpool.Pool) *AuthStore {
	s := &AuthStore{
		pool:    pool,
		touchCh: make(chan touchOp, touchBufferSize),
		stopCh:  make(chan struct{}),
	}
	go s.touchWorker()
	return s
}

// Stop signals the background touch worker to drain and exit. It is idempotent
// and safe to call concurrently with in-flight touch sends: touchCh is never
// closed, so a request that touches a session mid-shutdown cannot panic on a
// closed channel — it observes stopCh and skips instead (audit M5).
func (s *AuthStore) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
}

// enqueueTouch best-effort schedules a last-seen/last-used update. It never
// blocks (drops when the buffer is full) and never panics after Stop.
func (s *AuthStore) enqueueTouch(op touchOp) {
	select {
	case <-s.stopCh:
	case s.touchCh <- op:
	default:
	}
}

// touchWorker drains the touch channel and executes last-seen/last-used updates
// until Stop is called, then drains any buffered ops and exits.
func (s *AuthStore) touchWorker() {
	for {
		select {
		case <-s.stopCh:
			for {
				select {
				case op := <-s.touchCh:
					s.execTouch(op)
				default:
					return
				}
			}
		case op := <-s.touchCh:
			s.execTouch(op)
		}
	}
}

// execTouch runs a single touch update with a bounded timeout.
func (s *AuthStore) execTouch(op touchOp) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.pool.Exec(ctx, op.query, op.arg); err != nil {
		slog.Warn("touch update failed", "query", op.query, "err", err)
	}
}

// --- Users ---

// CreateUser inserts a new user and returns the created row.
func (s *AuthStore) CreateUser(ctx context.Context, username, passwordHash string, isAdmin bool) (model.User, error) {
	var u model.User
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (username, password_hash, is_admin)
		 VALUES ($1, $2, $3)
		 RETURNING id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at`,
		username, passwordHash, isAdmin,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
	if err != nil {
		return model.User{}, fmt.Errorf("create user: %w", err)
	}
	return u, nil
}

// GetUserByUsername returns a user by case-insensitive username lookup.
func (s *AuthStore) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	var u model.User
	err := s.pool.QueryRow(ctx,
		`SELECT id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at
		 FROM users WHERE LOWER(username) = LOWER($1)`,
		username,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
	if err != nil {
		return model.User{}, fmt.Errorf("get user by username: %w", err)
	}
	return u, nil
}

// GetUserByID returns a user by primary key.
func (s *AuthStore) GetUserByID(ctx context.Context, id [16]byte) (model.User, error) {
	var u model.User
	err := s.pool.QueryRow(ctx,
		`SELECT id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at
		 FROM users WHERE id = $1`,
		id,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
	if err != nil {
		return model.User{}, fmt.Errorf("get user by id: %w", err)
	}
	return u, nil
}

// UpdateLastLogin sets the last_login_at timestamp to now.
func (s *AuthStore) UpdateLastLogin(ctx context.Context, id [16]byte) error {
	_, err := s.pool.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("update last login: %w", err)
	}
	return nil
}

// ListUsers returns all users ordered by username.
func (s *AuthStore) ListUsers(ctx context.Context) ([]model.User, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at
		 FROM users ORDER BY username`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}

	return collectUsers(rows)
}

// SetUserActive enables or disables a user account.
func (s *AuthStore) SetUserActive(ctx context.Context, id [16]byte, active bool) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE users SET is_active = $2, updated_at = now() WHERE id = $1`,
		id, active)
	if err != nil {
		return fmt.Errorf("set user active: %w", err)
	}
	return nil
}

// UpdateEmail changes a user's email address.
func (s *AuthStore) UpdateEmail(ctx context.Context, id [16]byte, email string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE users SET email = $2, updated_at = now() WHERE id = $1`,
		id, email)
	if err != nil {
		return fmt.Errorf("update email: %w", err)
	}
	return nil
}

// UpdatePreferences replaces a user's preferences JSON.
func (s *AuthStore) UpdatePreferences(ctx context.Context, id [16]byte, prefs json.RawMessage) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE users SET preferences = $2, updated_at = now() WHERE id = $1`,
		id, prefs)
	if err != nil {
		return fmt.Errorf("update preferences: %w", err)
	}
	return nil
}

// ChangePassword sets the password hash of the user with the given id and ends
// that user's sessions. caller, as read when the request was authenticated by
// the session with sessionHash, must still have that session, the same
// password, an active account and, for another user's password, the admin flag.
// Otherwise it changes nothing and returns ErrHolderChanged.
func (s *AuthStore) ChangePassword(ctx context.Context, caller model.User, sessionHash string, id [16]byte, passwordHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after commit is a no-op.

	var ok bool
	err = tx.QueryRow(ctx,
		`SELECT true FROM users u JOIN sessions s ON s.user_id = u.id
		 WHERE s.token_hash = $1 AND s.expires_at > now()
		   AND u.id = $2 AND u.password_hash = $3 AND u.is_active AND (u.is_admin OR u.id = $4)
		 FOR UPDATE OF u FOR SHARE OF s`,
		sessionHash, caller.ID, caller.PasswordHash, id,
	).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrHolderChanged
	}
	if err != nil {
		return fmt.Errorf("lock caller: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`,
		id, passwordHash); err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id); err != nil {
		return fmt.Errorf("end sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// UpsertLDAPUser creates or updates a user sourced from LDAP.
// On conflict the email, is_admin, and auth_source fields are updated, and an
// is_admin change from true to false revokes the user's admin-scope API keys
// in the same transaction.
//
// A directory login takes over a same-name row that is not already an LDAP
// row, or that carries an OIDC link. The row's previous holder may be a
// different person, so the takeover ends what they held: their sessions are
// deleted, all their API keys are revoked, and the row's local password and
// OIDC link are cleared, in the same transaction.
// The is_active field is NOT touched — it remains under local admin control.
func (s *AuthStore) UpsertLDAPUser(ctx context.Context, username, email string, isAdmin bool) (model.User, error) {
	var u model.User
	var emailArg *string
	if email != "" {
		emailArg = &email
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.User{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after commit is a no-op.

	// A row must exist before it can be locked. Without this, an account
	// created under the name while this runs would keep its sessions and keys.
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (username, password_hash, auth_source) VALUES (LOWER($1), '', 'ldap')
		 ON CONFLICT (LOWER(username)) DO NOTHING`, username); err != nil {
		return model.User{}, fmt.Errorf("reserve ldap user: %w", err)
	}

	var (
		priorID  pgtype.UUID
		wasAdmin bool
		takeover bool
	)
	err = tx.QueryRow(ctx,
		`SELECT id, is_admin, auth_source <> 'ldap' OR oidc_issuer IS NOT NULL
		 FROM users WHERE LOWER(username) = LOWER($1) FOR UPDATE`,
		username,
	).Scan(&priorID, &wasAdmin, &takeover)
	if err != nil {
		return model.User{}, fmt.Errorf("lock ldap user: %w", err)
	}
	if takeover {
		if err := endPriorAccess(ctx, tx, priorID); err != nil {
			return model.User{}, err
		}
	}

	err = tx.QueryRow(ctx,
		`INSERT INTO users (username, email, password_hash, is_admin, auth_source)
		 VALUES (LOWER($1), $2, '', $3, 'ldap')
		 ON CONFLICT (LOWER(username))
		 DO UPDATE SET
		     email = EXCLUDED.email,
		     is_admin = EXCLUDED.is_admin,
		     auth_source = 'ldap',
		     password_hash = '',
		     oidc_issuer = NULL,
		     oidc_subject = NULL,
		     updated_at = now()
		 RETURNING id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at`,
		username, emailArg, isAdmin,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
	if err != nil {
		return model.User{}, fmt.Errorf("upsert ldap user: %w", err)
	}
	if err := revokeAdminKeysOnDemotion(ctx, tx, u.ID, wasAdmin, u.IsAdmin); err != nil {
		return model.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.User{}, fmt.Errorf("commit tx: %w", err)
	}
	return u, nil
}

// RevokeLDAPUser withdraws what the LDAP-sourced user with this username
// holds in taillight, for when the directory refuses that user after a
// successful password bind: it clears is_admin, which revokes the user's
// admin-scope API keys, and deletes the user's sessions, in one transaction.
// It is a no-op when no LDAP-sourced row has the username. The is_active
// field is NOT touched — it remains under local admin control.
func (s *AuthStore) RevokeLDAPUser(ctx context.Context, username string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after commit is a no-op.

	var id pgtype.UUID
	var wasAdmin bool
	err = tx.QueryRow(ctx,
		`SELECT id, is_admin FROM users
		 WHERE LOWER(username) = LOWER($1) AND auth_source = 'ldap'
		 FOR UPDATE`,
		username,
	).Scan(&id, &wasAdmin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock ldap user: %w", err)
	}

	if wasAdmin {
		if _, err := tx.Exec(ctx, `UPDATE users SET is_admin = false, updated_at = now() WHERE id = $1`, id); err != nil {
			return fmt.Errorf("clear admin: %w", err)
		}
	}
	if err := revokeAdminKeysOnDemotion(ctx, tx, id, wasAdmin, false); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id); err != nil {
		return fmt.Errorf("delete sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// endPriorAccess deletes the user's sessions and revokes all of its API keys
// inside tx, for a row whose holder changes.
func endPriorAccess(ctx context.Context, tx pgx.Tx, userID pgtype.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete prior sessions: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE api_keys SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`,
		userID); err != nil {
		return fmt.Errorf("revoke prior keys: %w", err)
	}
	return nil
}

// revokeAdminKeysOnDemotion revokes the user's admin-scope API keys when its
// admin flag changed from true to false inside tx. HasGrant already refuses
// such a key admin while its owner is not an admin; revoking it keeps a later
// re-promotion from bringing it back.
func revokeAdminKeysOnDemotion(ctx context.Context, tx pgx.Tx, userID pgtype.UUID, wasAdmin, isAdmin bool) error {
	if !wasAdmin || isAdmin {
		return nil
	}
	if _, err := tx.Exec(ctx,
		`UPDATE api_keys SET revoked_at = now()
		 WHERE user_id = $1 AND revoked_at IS NULL AND 'admin' = ANY(scopes)`,
		userID); err != nil {
		return fmt.Errorf("revoke admin keys: %w", err)
	}
	return nil
}

// maxOIDCUsernameAttempts bounds the numeric-suffix search when provisioning
// an OIDC user whose preferred username is already taken.
const maxOIDCUsernameAttempts = 5

// UpsertOIDCUser creates or updates a user sourced from an OIDC provider,
// keyed on the (issuer, subject) claim pair — deliberately not username,
// which is mutable profile data at the IdP. On subsequent logins email and
// is_admin are refreshed; the username stays as provisioned, and an is_admin
// change from true to false revokes the user's admin-scope API keys in the
// same transaction. The is_active field is NOT touched — it remains under
// local admin control.
//
// On first login the preferred username may collide with an existing
// local/LDAP account; the identity is then provisioned under a
// numeric-suffixed username instead. IdP-controlled claims never link to or
// take over a pre-existing account.
func (s *AuthStore) UpsertOIDCUser(ctx context.Context, issuer, subject, username, email string, isAdmin bool) (model.User, error) {
	var emailArg *string
	if email != "" {
		emailArg = &email
	}

	// Returning login: refresh profile data on the existing identity.
	u, found, err := s.refreshOIDCUser(ctx, issuer, subject, emailArg, isAdmin)
	if err != nil {
		return model.User{}, err
	}
	if found {
		return u, nil
	}

	// First login: provision. ON CONFLICT DO NOTHING on the username index
	// yields no row when the name is taken; try a numeric suffix instead.
	// (A concurrent first login for the same identity fails the unique
	// (issuer, subject) index instead — surfaced as an error, retry logs in.)
	for attempt := range maxOIDCUsernameAttempts {
		candidate := username
		if attempt > 0 {
			candidate = fmt.Sprintf("%s-%d", username, attempt+1)
		}
		err := s.pool.QueryRow(ctx,
			`INSERT INTO users (username, email, password_hash, is_admin, auth_source, oidc_issuer, oidc_subject)
			 VALUES (LOWER($1), $2, '', $3, 'oidc', $4, $5)
			 ON CONFLICT (LOWER(username)) DO NOTHING
			 RETURNING id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at`,
			candidate, emailArg, isAdmin, issuer, subject,
		).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
		if err == nil {
			return u, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return model.User{}, fmt.Errorf("provision oidc user: %w", err)
		}
	}
	return model.User{}, fmt.Errorf("provision oidc user: no free username for %q after %d attempts", username, maxOIDCUsernameAttempts)
}

// refreshOIDCUser updates email and is_admin on an existing OIDC identity and
// revokes its admin-scope API keys when is_admin changes from true to false.
// found is false when no OIDC-sourced user has the (issuer, subject) pair: a
// row another source has taken over is not the identity's to refresh.
func (s *AuthStore) refreshOIDCUser(ctx context.Context, issuer, subject string, emailArg *string, isAdmin bool) (u model.User, found bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.User{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after commit is a no-op.

	var wasAdmin bool
	err = tx.QueryRow(ctx,
		`SELECT is_admin FROM users
		 WHERE oidc_issuer = $1 AND oidc_subject = $2 AND auth_source = 'oidc'
		 FOR UPDATE`,
		issuer, subject,
	).Scan(&wasAdmin)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.User{}, false, nil
	}
	if err != nil {
		return model.User{}, false, fmt.Errorf("lock oidc user: %w", err)
	}

	err = tx.QueryRow(ctx,
		`UPDATE users SET
		     email = $3,
		     is_admin = $4,
		     auth_source = 'oidc',
		     updated_at = now()
		 WHERE oidc_issuer = $1 AND oidc_subject = $2 AND auth_source = 'oidc'
		 RETURNING id, username, email, password_hash, is_active, is_admin, auth_source, preferences, created_at, updated_at, last_login_at`,
		issuer, subject, emailArg, isAdmin,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
	if err != nil {
		return model.User{}, false, fmt.Errorf("update oidc user: %w", err)
	}
	if err := revokeAdminKeysOnDemotion(ctx, tx, u.ID, wasAdmin, u.IsAdmin); err != nil {
		return model.User{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.User{}, false, fmt.Errorf("commit tx: %w", err)
	}
	return u, true, nil
}

// --- Sessions ---

// CreateSession inserts a new session row for user as the caller read it. It
// returns ErrHolderChanged when the account has changed since. ip is stored
// without an IPv6 zone, which inet refuses.
func (s *AuthStore) CreateSession(ctx context.Context, tokenHash string, user model.User, expiresAt time.Time, ip, userAgent string) error {
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at, ip_address, user_agent)
		 SELECT $1::text, u.id, $3::timestamptz, split_part($4::text, '%', 1)::inet, $5::text
		 FROM users u WHERE u.id = $2 AND u.auth_source = $6 AND u.password_hash = $7 AND u.is_active FOR SHARE`,
		tokenHash, user.ID, expiresAt, ip, userAgent, user.AuthSource, user.PasswordHash)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrHolderChanged
	}
	return nil
}

// GetSession looks up a session by token hash, joining the user.
// Returns pgx.ErrNoRows if the session is expired or the user is inactive.
func (s *AuthStore) GetSession(ctx context.Context, tokenHash string) (model.SessionWithUser, error) {
	var sw model.SessionWithUser
	err := s.pool.QueryRow(ctx,
		`SELECT s.token_hash, s.user_id, s.created_at, s.expires_at, s.last_seen_at,
		        s.ip_address::text, s.user_agent,
		        u.id, u.username, u.email, u.password_hash, u.is_active, u.is_admin, u.auth_source, u.preferences, u.created_at, u.updated_at, u.last_login_at
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = $1
		   AND s.expires_at > now()
		   AND u.is_active = true`,
		tokenHash,
	).Scan(
		&sw.Session.TokenHash, &sw.Session.UserID, &sw.Session.CreatedAt,
		&sw.Session.ExpiresAt, &sw.Session.LastSeenAt, &sw.Session.IPAddress, &sw.Session.UserAgent,
		&sw.User.ID, &sw.User.Username, &sw.User.Email, &sw.User.PasswordHash, &sw.User.IsActive, &sw.User.IsAdmin, &sw.User.AuthSource, &sw.User.Preferences,
		&sw.User.CreatedAt, &sw.User.UpdatedAt, &sw.User.LastLoginAt,
	)
	if err != nil {
		return model.SessionWithUser{}, fmt.Errorf("get session: %w", err)
	}
	return sw, nil
}

// DeleteSession removes a session by token hash.
func (s *AuthStore) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// DeleteUserSessions removes all sessions for a user.
func (s *AuthStore) DeleteUserSessions(ctx context.Context, userID [16]byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("delete user sessions: %w", err)
	}
	return nil
}

// PruneUserSessions keeps the most recent `keep` sessions for a user and
// deletes the rest. This prevents unbounded session accumulation.
func (s *AuthStore) PruneUserSessions(ctx context.Context, userID [16]byte, keep int) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM sessions
		 WHERE user_id = $1
		   AND token_hash NOT IN (
		       SELECT token_hash FROM sessions
		       WHERE user_id = $1
		       ORDER BY created_at DESC
		       LIMIT $2
		   )`,
		userID, keep)
	if err != nil {
		return fmt.Errorf("prune user sessions: %w", err)
	}
	return nil
}

// CleanExpiredSessions deletes all expired sessions.
func (s *AuthStore) CleanExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("clean expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// --- API Keys ---

// CreateAPIKey inserts a new API key row for user as the caller read it. It
// returns ErrHolderChanged when the account has changed since.
func (s *AuthStore) CreateAPIKey(ctx context.Context, user model.User, name, keyHash, keyPrefix string, scopes []string, expiresAt *time.Time) (model.APIKeyRow, error) {
	var k model.APIKeyRow
	err := s.pool.QueryRow(ctx,
		`INSERT INTO api_keys (user_id, name, key_hash, key_prefix, scopes, expires_at)
		 SELECT u.id, $2::text, $3::text, $4::text, $5::text[], $6::timestamptz
		 FROM users u WHERE u.id = $1 AND u.auth_source = $7 AND u.password_hash = $8 AND u.is_active FOR SHARE
		 RETURNING id, user_id, name, key_hash, key_prefix, scopes, expires_at, revoked_at, last_used_at, created_at`,
		user.ID, name, keyHash, keyPrefix, scopes, expiresAt, user.AuthSource, user.PasswordHash,
	).Scan(&k.ID, &k.UserID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.Scopes,
		&k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.APIKeyRow{}, ErrHolderChanged
	}
	if err != nil {
		return model.APIKeyRow{}, fmt.Errorf("create api key: %w", err)
	}
	return k, nil
}

// externalAdminKeyDays is how long after its owner's last login an admin-scope
// key of an LDAP or OIDC account works. Taillight learns that the directory
// has withdrawn somebody only when they log in, so without this an admin who
// left would keep access through a key.
const externalAdminKeyDays = 30

// GetAPIKeyByHash looks up an active API key by its SHA-256 hash.
// Returns pgx.ErrNoRows if the key is revoked, expired, or the user is inactive.
func (s *AuthStore) GetAPIKeyByHash(ctx context.Context, keyHash string) (model.APIKeyWithUser, error) {
	var kw model.APIKeyWithUser
	err := s.pool.QueryRow(ctx,
		`SELECT k.id, k.user_id, k.name, k.key_hash, k.key_prefix, k.scopes,
		        k.expires_at, k.revoked_at, k.last_used_at, k.created_at,
		        u.id, u.username, u.email, u.password_hash, u.is_active, u.is_admin, u.auth_source, u.preferences, u.created_at, u.updated_at, u.last_login_at
		 FROM api_keys k
		 JOIN users u ON u.id = k.user_id
		 WHERE k.key_hash = $1
		   AND k.revoked_at IS NULL
		   AND (k.expires_at IS NULL OR k.expires_at > now())
		   AND u.is_active = true
		   AND (u.auth_source = 'local'
		        OR NOT 'admin' = ANY(k.scopes)
		        OR u.last_login_at > now() - make_interval(days => $2))`,
		keyHash, externalAdminKeyDays,
	).Scan(
		&kw.Key.ID, &kw.Key.UserID, &kw.Key.Name, &kw.Key.KeyHash, &kw.Key.KeyPrefix, &kw.Key.Scopes,
		&kw.Key.ExpiresAt, &kw.Key.RevokedAt, &kw.Key.LastUsedAt, &kw.Key.CreatedAt,
		&kw.User.ID, &kw.User.Username, &kw.User.Email, &kw.User.PasswordHash, &kw.User.IsActive, &kw.User.IsAdmin, &kw.User.AuthSource, &kw.User.Preferences,
		&kw.User.CreatedAt, &kw.User.UpdatedAt, &kw.User.LastLoginAt,
	)
	if err != nil {
		return model.APIKeyWithUser{}, fmt.Errorf("get api key by hash: %w", err)
	}

	// Touch last_used asynchronously via bounded worker.
	s.enqueueTouch(touchOp{
		query: `UPDATE api_keys SET last_used_at = now() WHERE id = $1`,
		arg:   kw.Key.ID,
	})

	return kw, nil
}

// ListAllAPIKeys returns every API key with its owner's username, including
// revoked ones. Visibility is deliberately global: any authenticated user can
// see who owns which key (revocation stays owner-or-admin).
func (s *AuthStore) ListAllAPIKeys(ctx context.Context) ([]model.APIKeyRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT k.id, k.user_id, u.username, k.name, k.key_hash, k.key_prefix, k.scopes,
		        k.expires_at, k.revoked_at, k.last_used_at, k.created_at
		 FROM api_keys k
		 JOIN users u ON u.id = k.user_id
		 ORDER BY k.created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}

	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.APIKeyRow, error) {
		var k model.APIKeyRow
		err := row.Scan(&k.ID, &k.UserID, &k.Owner, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.Scopes,
			&k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt)
		return k, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan api key: %w", err)
	}
	return keys, nil
}

// RevokeAPIKey marks an API key as revoked.
func (s *AuthStore) RevokeAPIKey(ctx context.Context, id [16]byte) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE api_keys SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`,
		id)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	return nil
}

// GetAPIKeyByID returns an API key by its primary key.
func (s *AuthStore) GetAPIKeyByID(ctx context.Context, id [16]byte) (model.APIKeyRow, error) {
	var k model.APIKeyRow
	err := s.pool.QueryRow(ctx,
		`SELECT id, user_id, name, key_hash, key_prefix, scopes, expires_at, revoked_at, last_used_at, created_at
		 FROM api_keys WHERE id = $1`,
		id,
	).Scan(&k.ID, &k.UserID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.Scopes, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt)
	if err != nil {
		return model.APIKeyRow{}, fmt.Errorf("get api key by id: %w", err)
	}
	return k, nil
}

// GetSessionUser implements auth.SessionLookup.
func (s *AuthStore) GetSessionUser(ctx context.Context, tokenHash string) (*model.User, error) {
	sw, err := s.GetSession(ctx, tokenHash)
	if err != nil {
		return nil, err
	}
	return &sw.User, nil
}

// GetAPIKeyUser implements auth.APIKeyLookup.
func (s *AuthStore) GetAPIKeyUser(ctx context.Context, keyHash string) (*model.User, []string, pgtype.UUID, error) {
	kw, err := s.GetAPIKeyByHash(ctx, keyHash)
	if err != nil {
		return nil, nil, pgtype.UUID{}, err
	}
	return &kw.User, kw.Key.Scopes, kw.Key.ID, nil
}

func collectUsers(rows pgx.Rows) ([]model.User, error) {
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.User, error) {
		var u model.User
		err := row.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.IsActive, &u.IsAdmin, &u.AuthSource, &u.Preferences,
			&u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt)
		return u, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	return users, nil
}
