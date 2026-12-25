package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/lasseh/taillight/internal/auth"
	"github.com/lasseh/taillight/internal/ldap"
	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/internal/postgres"
)

// mockAuthStore implements AuthStore for testing.
type mockAuthStore struct {
	user        model.User
	userErr     error
	users       []model.User
	usersErr    error
	sessionErr  error
	sessionDel  error
	pruneErr    error
	updateLogin error
	keys        []model.APIKeyRow
	keysErr     error
	createKey   model.APIKeyRow
	createErr   error
	keyUser     model.User // passed to CreateAPIKey
	revokeErr   error
	keyByID     model.APIKeyRow
	keyByIDErr  error
	activeErr   error
	delSessErr  error
	updatePwErr error
	emailErr    error
	refetchUser model.User
	refetchErr  error

	sessionExpiresAt time.Time // expiry passed to the last CreateSession
}

func (m *mockAuthStore) CreateUser(_ context.Context, _, _ string, _ bool) (model.User, error) {
	return m.user, m.userErr
}

func (m *mockAuthStore) GetUserByUsername(_ context.Context, _ string) (model.User, error) {
	return m.user, m.userErr
}

func (m *mockAuthStore) GetUserByID(_ context.Context, _ [16]byte) (model.User, error) {
	if m.refetchErr != nil {
		return model.User{}, m.refetchErr
	}
	return m.refetchUser, nil
}

func (m *mockAuthStore) UpdateLastLogin(_ context.Context, _ [16]byte) error {
	return m.updateLogin
}

func (m *mockAuthStore) UpdateEmail(_ context.Context, _ [16]byte, _ string) error {
	return m.emailErr
}

func (m *mockAuthStore) ListUsers(_ context.Context) ([]model.User, error) {
	return m.users, m.usersErr
}

func (m *mockAuthStore) SetUserActive(_ context.Context, _ [16]byte, _ bool) error {
	return m.activeErr
}

func (m *mockAuthStore) ChangePassword(_ context.Context, _ model.User, _ string, _ [16]byte, _ string) error {
	return m.updatePwErr
}

func (m *mockAuthStore) CreateSession(_ context.Context, _ string, _ model.User, expiresAt time.Time, _, _ string) error {
	m.sessionExpiresAt = expiresAt
	return m.sessionErr
}

func (m *mockAuthStore) GetSession(_ context.Context, _ string) (model.SessionWithUser, error) {
	return model.SessionWithUser{}, nil
}

func (m *mockAuthStore) DeleteSession(_ context.Context, _ string) error {
	return m.sessionDel
}

func (m *mockAuthStore) DeleteUserSessions(_ context.Context, _ [16]byte) error {
	return m.delSessErr
}

func (m *mockAuthStore) PruneUserSessions(_ context.Context, _ [16]byte, _ int) error {
	return m.pruneErr
}

func (m *mockAuthStore) CleanExpiredSessions(_ context.Context) (int64, error) {
	return 0, nil
}

func (m *mockAuthStore) CreateAPIKey(_ context.Context, user model.User, _, _, _ string, _ []string, _ *time.Time) (model.APIKeyRow, error) {
	m.keyUser = user
	return m.createKey, m.createErr
}

func (m *mockAuthStore) GetAPIKeyByHash(_ context.Context, _ string) (model.APIKeyWithUser, error) {
	return model.APIKeyWithUser{}, nil
}

func (m *mockAuthStore) ListAllAPIKeys(_ context.Context) ([]model.APIKeyRow, error) {
	return m.keys, m.keysErr
}

func (m *mockAuthStore) RevokeAPIKey(_ context.Context, _ [16]byte) error {
	return m.revokeErr
}

func (m *mockAuthStore) GetAPIKeyByID(_ context.Context, _ [16]byte) (model.APIKeyRow, error) {
	return m.keyByID, m.keyByIDErr
}

func (m *mockAuthStore) UpdatePreferences(_ context.Context, _ [16]byte, _ json.RawMessage) error {
	return nil
}

func (m *mockAuthStore) UpsertLDAPUser(_ context.Context, _, _ string, _ bool) (model.User, error) {
	return m.user, m.userErr
}

func (m *mockAuthStore) UpsertOIDCUser(_ context.Context, _, _, _, _ string, _ bool) (model.User, error) {
	return m.user, m.userErr
}

func (m *mockAuthStore) RevokeLDAPUser(_ context.Context, _ string) error {
	return nil
}

func testUser(t *testing.T) model.User {
	t.Helper()
	hash, err := auth.HashPassword("correctpassword")
	if err != nil {
		t.Fatal(err)
	}
	return model.User{
		ID:           pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
		Username:     "testuser",
		PasswordHash: hash,
		IsActive:     true,
		AuthSource:   "local",
		CreatedAt:    time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestLogin(t *testing.T) {
	user := testUser(t)

	tests := []struct {
		name       string
		body       string
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "success",
			body:       `{"username":"testuser","password":"correctpassword"}`,
			store:      &mockAuthStore{user: user},
			wantStatus: http.StatusOK,
		},
		{
			name:       "invalid json",
			body:       `{bad json}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty username",
			body:       `{"username":"","password":"pass"}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty password",
			body:       `{"username":"user","password":""}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "user not found",
			body:       `{"username":"noone","password":"pass"}`,
			store:      &mockAuthStore{userErr: pgx.ErrNoRows},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong password",
			body:       `{"username":"testuser","password":"wrongpassword"}`,
			store:      &mockAuthStore{user: user},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "inactive user",
			body: `{"username":"testuser","password":"correctpassword"}`,
			store: func() *mockAuthStore {
				u := user
				u.IsActive = false
				return &mockAuthStore{user: u}
			}(),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "db error",
			body:       `{"username":"testuser","password":"pass"}`,
			store:      &mockAuthStore{userErr: errors.New("db down")},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "session creation error",
			body:       `{"username":"testuser","password":"correctpassword"}`,
			store:      &mockAuthStore{user: user, sessionErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "account changed holder",
			body:       `{"username":"testuser","password":"correctpassword"}`,
			store:      &mockAuthStore{user: user, sessionErr: postgres.ErrHolderChanged},
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.Login(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}

			if got, want := setsSessionCookie(rec), tt.wantStatus == http.StatusOK; got != want {
				t.Errorf("sets a session cookie = %v, want %v", got, want)
			}

			if tt.wantStatus == http.StatusOK {
				// Verify response body contains user info.
				var resp loginResponse
				if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if resp.User.Username != "testuser" {
					t.Errorf("got username %q, want %q", resp.User.Username, "testuser")
				}
			}
		})
	}
}

// TestEstablishSessionLifetime pins the session lifetime per account source:
// LDAP and OIDC sessions and cookies last 12 hours, local ones 30 days.
func TestEstablishSessionLifetime(t *testing.T) {
	tests := []struct {
		source string
		want   time.Duration
	}{
		{auth.SourceLocal, 30 * 24 * time.Hour},
		{auth.SourceLDAP, 12 * time.Hour},
		{auth.SourceOIDC, 12 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			store := &mockAuthStore{}
			h := NewAuthHandler(store, nil, nil, false)
			user := model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "dana", IsActive: true, AuthSource: tt.source}
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/login", nil)
			rec := httptest.NewRecorder()

			before := time.Now()
			if err := h.establishSession(rec, req, user); err != nil {
				t.Fatalf("establishSession: %v", err)
			}

			if got := store.sessionExpiresAt.Sub(before); got < tt.want || got > tt.want+time.Minute {
				t.Errorf("session expires in %v, want %v", got, tt.want)
			}
			var cookie *http.Cookie
			for _, c := range rec.Result().Cookies() {
				if c.Name == sessionCookieName {
					cookie = c
				}
			}
			if cookie == nil {
				t.Fatal("no session cookie set")
			}
			if cookie.MaxAge != int(tt.want.Seconds()) {
				t.Errorf("cookie MaxAge = %d, want %d", cookie.MaxAge, int(tt.want.Seconds()))
			}
		})
	}
}

func TestLogout(t *testing.T) {
	tests := []struct {
		name       string
		cookie     *http.Cookie
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "success",
			cookie:     &http.Cookie{Name: sessionCookieName, Value: "some-token"},
			store:      &mockAuthStore{},
			wantStatus: http.StatusOK,
		},
		{
			name:       "no cookie",
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "delete session error still clears cookie",
			cookie:     &http.Cookie{Name: sessionCookieName, Value: "some-token"},
			store:      &mockAuthStore{sessionDel: errors.New("db error")},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/logout", nil)
			if tt.cookie != nil {
				req.AddCookie(tt.cookie)
			}
			rec := httptest.NewRecorder()

			h.Logout(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}

			if tt.wantStatus == http.StatusOK {
				// Verify cookie is cleared.
				cookies := rec.Result().Cookies()
				for _, c := range cookies {
					if c.Name == sessionCookieName && c.MaxAge != -1 {
						t.Error("expected tl_session cookie MaxAge to be -1")
					}
				}
			}
		})
	}
}

func TestLogoutAll(t *testing.T) {
	user := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "testuser", IsActive: true}

	tests := []struct {
		name       string
		user       *model.User
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "success",
			user:       user,
			store:      &mockAuthStore{},
			wantStatus: http.StatusOK,
		},
		{
			name:       "not authenticated",
			user:       nil,
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "store error",
			user:       user,
			store:      &mockAuthStore{delSessErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/sessions/revoke-all", nil)
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			rec := httptest.NewRecorder()

			h.LogoutAll(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}

			if tt.wantStatus == http.StatusOK {
				// Verify cookie is cleared.
				for _, c := range rec.Result().Cookies() {
					if c.Name == sessionCookieName && c.MaxAge != -1 {
						t.Error("expected tl_session cookie MaxAge to be -1")
					}
				}
			}
		})
	}
}

// downDirectory is an LDAP directory that cannot be reached.
type downDirectory struct{}

func (downDirectory) Authenticate(context.Context, string, string) (*ldap.Result, error) {
	return nil, errors.New("connection refused")
}

// TestLogin_DirectoryDown: a user the directory would know must not read that
// their password is wrong, and a local account still logs in.
func TestLogin_DirectoryDown(t *testing.T) {
	shared := loginRL // spent by the other login tests
	loginRL = newIPRateLimiter(loginRateLimit, loginRateBurst, loginLimiterTTL)
	t.Cleanup(func() { loginRL = shared })
	for _, tt := range []struct {
		name, password string
		store          *mockAuthStore
		wantStatus     int
	}{
		{"no local account", "x", &mockAuthStore{userErr: pgx.ErrNoRows}, http.StatusServiceUnavailable},
		{"local account, wrong password", "x", &mockAuthStore{user: testUser(t)}, http.StatusServiceUnavailable},
		{"local account", "correctpassword", &mockAuthStore{user: testUser(t)}, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, downDirectory{}, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/login",
				strings.NewReader(`{"username":"testuser","password":"`+tt.password+`"}`))
			rec := httptest.NewRecorder()
			h.Login(rec, req)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body)
			}
		})
	}
}

// TestLoginDoesNotLogUnknownNames: people type their password in the username
// field, and the API's own log can be shipped into applog.
func TestLoginDoesNotLogUnknownNames(t *testing.T) {
	shared := loginRL // spent by the other login tests
	loginRL = newIPRateLimiter(loginRateLimit, loginRateBurst, loginLimiterTTL)
	t.Cleanup(func() { loginRL = shared })

	for name, tt := range map[string]struct {
		store     *mockAuthStore
		dir       ldap.Authenticator
		wantNamed bool
	}{
		"unknown user":                 {&mockAuthStore{userErr: pgx.ErrNoRows}, nil, false},
		"unknown user, directory down": {&mockAuthStore{userErr: pgx.ErrNoRows}, downDirectory{}, false},
		"wrong password":               {&mockAuthStore{user: testUser(t)}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			ctx := context.WithValue(context.Background(), ctxKeyLogger{}, slog.New(slog.NewTextHandler(&log, nil)))
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/auth/login",
				strings.NewReader(`{"username":"typed-name","password":"x"}`))
			NewAuthHandler(tt.store, tt.dir, nil, false).Login(httptest.NewRecorder(), req)
			if !strings.Contains(log.String(), "login failed") {
				t.Fatalf("no failure logged: %s", &log)
			}
			if got := strings.Contains(log.String(), "typed-name"); got != tt.wantNamed {
				t.Errorf("name logged = %v, want %v: %s", got, tt.wantNamed, &log)
			}
		})
	}
}

// userWrite returns a PATCH on a /auth/users/{id} route by caller, with a
// session cookie.
func userWrite(caller *model.User, id, body string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	ctx := context.WithValue(auth.WithUser(context.Background(), caller), chi.RouteCtxKey, rctx)
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "token"})
	return req
}

// TestSessionsNotEnded: the caller must learn that the old sessions still work.
func TestSessionsNotEnded(t *testing.T) {
	admin := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "admin", IsAdmin: true, IsActive: true}
	h := NewAuthHandler(&mockAuthStore{delSessErr: errors.New("db down")}, nil, nil, false)
	rec := httptest.NewRecorder()
	h.SetUserActive(rec, userWrite(admin, "00000002-0000-0000-0000-000000000000", `{"active":false}`))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "sessions could not be ended") {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

func TestUpdateUserPasswordStoreErrors(t *testing.T) {
	admin := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "admin", IsAdmin: true, IsActive: true}
	for err, want := range map[error]int{
		nil:                       http.StatusOK,
		postgres.ErrHolderChanged: http.StatusUnauthorized,
		errors.New("db down"):     http.StatusInternalServerError,
	} {
		h := NewAuthHandler(&mockAuthStore{updatePwErr: err}, nil, nil, false)
		rec := httptest.NewRecorder()
		h.UpdateUserPassword(rec, userWrite(admin, "00000002-0000-0000-0000-000000000000", `{"password":"longenough"}`))
		if rec.Code != want {
			t.Errorf("store error %v: status %d, want %d", err, rec.Code, want)
		}
	}
}

// TestOwnPasswordAttemptsAreLimited: a session must not allow more guesses at
// the current password than the login page does.
func TestOwnPasswordAttemptsAreLimited(t *testing.T) {
	user := testUser(t)
	user.ID.Bytes = [16]byte{0x30} // no other test shares this bucket
	h := NewAuthHandler(&mockAuthStore{}, nil, nil, false)
	change := func(current string) int {
		rec := httptest.NewRecorder()
		h.UpdateUserPassword(rec, userWrite(&user, formatUUID(user.ID.Bytes), `{"current_password":"`+current+`","password":"longenough"}`))
		return rec.Code
	}
	if code := change("wrong"); code != http.StatusForbidden {
		t.Fatalf("first attempt: status %d, want 403", code)
	}
	if got := passwordRL.limiters[formatUUID(user.ID.Bytes)].limiter.Tokens(); got >= loginRateBurst {
		t.Errorf("%v tokens left, want fewer than %d after an attempt", got, loginRateBurst)
	}
	// Drained here: a bcrypt check per attempt is slow enough to refill it.
	for passwordRL.allow(formatUUID(user.ID.Bytes)) {
	}
	if code := change("correctpassword"); code != http.StatusTooManyRequests {
		t.Errorf("attempt after the burst: status %d, want 429", code)
	}
}

func TestRevokeUserSessions(t *testing.T) {
	admin := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "admin", IsAdmin: true, IsActive: true}
	regular := &model.User{ID: pgtype.UUID{Bytes: [16]byte{2}, Valid: true}, Username: "user", IsAdmin: false, IsActive: true}

	tests := []struct {
		name       string
		user       *model.User
		userID     string
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "admin success",
			user:       admin,
			userID:     "00000002-0000-0000-0000-000000000000",
			store:      &mockAuthStore{},
			wantStatus: http.StatusOK,
		},
		{
			name:       "not authenticated",
			user:       nil,
			userID:     "00000002-0000-0000-0000-000000000000",
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "non-admin forbidden",
			user:       regular,
			userID:     "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "invalid uuid",
			user:       admin,
			userID:     "not-a-uuid",
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "store error",
			user:       admin,
			userID:     "00000002-0000-0000-0000-000000000000",
			store:      &mockAuthStore{delSessErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)

			r := chi.NewRouter()
			r.Post("/users/{id}/revoke-sessions", h.RevokeUserSessions)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/users/"+tt.userID+"/revoke-sessions", nil)
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			rec := httptest.NewRecorder()

			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestMe(t *testing.T) {
	tests := []struct {
		name       string
		user       *model.User
		wantStatus int
	}{
		{
			name:       "authenticated",
			user:       &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "me", IsActive: true, CreatedAt: time.Now()},
			wantStatus: http.StatusOK,
		},
		{
			name:       "not authenticated",
			user:       nil,
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(&mockAuthStore{}, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/auth/me", nil)
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			rec := httptest.NewRecorder()

			h.Me(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestCreateKey(t *testing.T) {
	user := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, AuthSource: "local", Username: "testuser", IsActive: true}
	admin := &model.User{ID: pgtype.UUID{Bytes: [16]byte{2}, Valid: true}, AuthSource: "local", Username: "admin", IsActive: true, IsAdmin: true}

	tests := []struct {
		name       string
		user       *model.User
		scopes     []string // caller's API key scopes; nil = session
		body       string
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "success",
			user:       user,
			body:       `{"name":"my-key","scopes":["read"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "admin key of a non-admin owner cannot grant admin scope",
			user:       user,
			scopes:     []string{"admin"},
			body:       `{"name":"my-key","scopes":["admin"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin-owned admin key can grant admin scope",
			user:       admin,
			scopes:     []string{"admin"},
			body:       `{"name":"my-key","scopes":["admin"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "not authenticated",
			user:       nil,
			body:       `{"name":"my-key","scopes":["read"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid json",
			user:       user,
			body:       `{bad}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty name",
			user:       user,
			body:       `{"name":"","scopes":["read"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing scopes",
			user:       user,
			body:       `{"name":"my-key"}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "invalid scope",
			user:       user,
			body:       `{"name":"my-key","scopes":["bogus"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "store error",
			user:       user,
			body:       `{"name":"my-key","scopes":["read"]}`,
			store:      &mockAuthStore{createErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "account changed holder",
			user:       user,
			body:       `{"name":"my-key","scopes":["read"]}`,
			store:      &mockAuthStore{createErr: postgres.ErrHolderChanged},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "non-admin cannot grant admin scope",
			user:       user,
			body:       `{"name":"my-key","scopes":["admin"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin can grant admin scope",
			user:       admin,
			body:       `{"name":"my-key","scopes":["admin"]}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "with expires_at",
			user:       user,
			body:       `{"name":"my-key","scopes":["ingest"],"expires_at":"2030-01-01T00:00:00Z"}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "invalid expires_at",
			user:       user,
			body:       `{"name":"my-key","scopes":["read"],"expires_at":"not-a-date"}`,
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/keys", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			if tt.scopes != nil {
				req = req.WithContext(auth.WithScopes(req.Context(), tt.scopes))
			}
			rec := httptest.NewRecorder()

			h.CreateKey(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusCreated && tt.store.keyUser.AuthSource != tt.user.AuthSource {
				t.Errorf("key created for auth source %q, want the session user's %q", tt.store.keyUser.AuthSource, tt.user.AuthSource)
			}
		})
	}
}

func TestListKeys(t *testing.T) {
	user := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "testuser"}

	otherKeys := []model.APIKeyRow{
		{ID: pgtype.UUID{Bytes: [16]byte{10}, Valid: true}, UserID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Owner: "testuser", Name: "mine"},
		{ID: pgtype.UUID{Bytes: [16]byte{11}, Valid: true}, UserID: pgtype.UUID{Bytes: [16]byte{2}, Valid: true}, Owner: "otheruser", Name: "theirs"},
	}

	tests := []struct {
		name       string
		user       *model.User
		store      *mockAuthStore
		wantStatus int
		wantKeys   int
	}{
		{
			name:       "success",
			user:       user,
			store:      &mockAuthStore{keys: []model.APIKeyRow{}},
			wantStatus: http.StatusOK,
		},
		{
			name:       "returns all users' keys with owner",
			user:       user,
			store:      &mockAuthStore{keys: otherKeys},
			wantStatus: http.StatusOK,
			wantKeys:   2,
		},
		{
			name:       "not authenticated",
			user:       nil,
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "store error",
			user:       user,
			store:      &mockAuthStore{keysErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/auth/keys", nil)
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			rec := httptest.NewRecorder()

			h.ListKeys(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantKeys > 0 {
				var resp struct {
					Data []model.APIKeyRow `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if len(resp.Data) != tt.wantKeys {
					t.Errorf("got %d keys, want %d", len(resp.Data), tt.wantKeys)
				}
				for _, k := range resp.Data {
					if k.Owner == "" {
						t.Errorf("key %q missing owner", k.Name)
					}
				}
			}
		})
	}
}

func TestRevokeKey(t *testing.T) {
	user := &model.User{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Username: "testuser"}
	admin := &model.User{ID: pgtype.UUID{Bytes: [16]byte{3}, Valid: true}, Username: "admin", IsAdmin: true}
	ownedKey := model.APIKeyRow{
		ID:     pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
		UserID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, // matches user
	}
	otherUsersKey := model.APIKeyRow{
		ID:     pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
		UserID: pgtype.UUID{Bytes: [16]byte{99}, Valid: true},
	}

	tests := []struct {
		name       string
		user       *model.User
		scopes     []string // caller's API key scopes; nil = session
		keyID      string
		store      *mockAuthStore
		wantStatus int
	}{
		{
			name:       "admin session revokes another user's key",
			user:       admin,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusOK,
		},
		{
			name:       "admin-owned admin key revokes another user's key",
			user:       admin,
			scopes:     []string{"admin"},
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusOK,
		},
		{
			name:       "admin-owned ingest key cannot revoke another user's key",
			user:       admin,
			scopes:     []string{"ingest"},
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin-owned read key cannot revoke another user's key",
			user:       admin,
			scopes:     []string{"read"},
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin-owned key with no scopes cannot revoke another user's key",
			user:       admin,
			scopes:     []string{},
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin key of a non-admin owner cannot revoke another user's key",
			user:       user,
			scopes:     []string{"admin"},
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: otherUsersKey},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "success",
			user:       user,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: ownedKey},
			wantStatus: http.StatusOK,
		},
		{
			name:       "not authenticated",
			user:       nil,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid uuid",
			user:       user,
			keyID:      "not-a-uuid",
			store:      &mockAuthStore{},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "key not found",
			user:       user,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByIDErr: pgx.ErrNoRows},
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "key lookup fails",
			user:       user,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByIDErr: errors.New("db down")},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:  "other users key forbidden",
			user:  user,
			keyID: "00000001-0000-0000-0000-000000000000",
			store: &mockAuthStore{keyByID: model.APIKeyRow{
				ID:     pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
				UserID: pgtype.UUID{Bytes: [16]byte{99}, Valid: true}, // different user
			}},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "store error",
			user:       user,
			keyID:      "00000001-0000-0000-0000-000000000000",
			store:      &mockAuthStore{keyByID: ownedKey, revokeErr: errors.New("db error")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewAuthHandler(tt.store, nil, nil, false)

			// Use chi router to inject URL params.
			r := chi.NewRouter()
			r.Delete("/keys/{id}", h.RevokeKey)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/keys/"+tt.keyID, nil)
			if tt.user != nil {
				req = req.WithContext(auth.WithUser(req.Context(), tt.user))
			}
			if tt.scopes != nil {
				ctx := auth.WithScopes(req.Context(), tt.scopes)
				req = req.WithContext(auth.WithAPIKeyID(ctx, pgtype.UUID{Bytes: [16]byte{7}, Valid: true}))
			}
			rec := httptest.NewRecorder()

			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestFormatUUID(t *testing.T) {
	id := [16]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}
	got := formatUUID(id)
	want := "01020304-0506-0708-090a-0b0c0d0e0f10"
	if got != want {
		t.Errorf("formatUUID() = %q, want %q", got, want)
	}
}

func TestParseUUID(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "valid with hyphens", input: "01020304-0506-0708-090a-0b0c0d0e0f10"},
		{name: "valid without hyphens", input: "0102030405060708090a0b0c0d0e0f10"},
		{name: "too short", input: "0102", wantErr: true},
		{name: "invalid hex", input: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseUUID(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseUUID(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestGravatarURL(t *testing.T) {
	tests := []struct {
		name  string
		email *string
	}{
		{name: "nil email", email: nil},
		{name: "valid email", email: new("user@example.com")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gravatarURL(tt.email)
			if got == "" {
				t.Error("expected non-empty gravatar URL")
			}
			if !bytes.Contains([]byte(got), []byte("gravatar.com/avatar/")) {
				t.Errorf("expected gravatar URL, got %q", got)
			}
		})
	}
}

func TestIsSecureRequest(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "http", want: false},
		{name: "x-forwarded-proto https", header: "https", want: true},
		{name: "x-forwarded-proto http", header: "http", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
			if tt.header != "" {
				req.Header.Set("X-Forwarded-Proto", tt.header)
			}
			got := isSecureRequest(req)
			if got != tt.want {
				t.Errorf("isSecureRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}
