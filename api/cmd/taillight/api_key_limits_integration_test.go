package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/auth"
	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/internal/postgres"
)

// storeSession creates a user and a session for it directly in the store and
// returns the user and the session cookie. It does not log in, so it leaves
// the per-IP login rate limit, shared by every test in the package, unspent.
func storeSession(t *testing.T, authStore *postgres.AuthStore, username string, isAdmin bool) (model.User, *http.Cookie) {
	t.Helper()
	ctx := context.Background()
	u, err := authStore.CreateUser(ctx, username, "unused-hash", isAdmin)
	if err != nil {
		t.Fatalf("CreateUser %s: %v", username, err)
	}
	raw, hash, err := auth.GenerateSessionToken()
	if err != nil {
		t.Fatalf("GenerateSessionToken: %v", err)
	}
	if err := authStore.CreateSession(ctx, hash, u, time.Now().Add(time.Hour), "192.0.2.1", "test"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return u, &http.Cookie{Name: "tl_session", Value: raw}
}

// newKey mints an API key with the given scopes through the API and returns
// the raw key and its id.
func newKey(t *testing.T, router http.Handler, session *http.Cookie, scopes string) (key, id string) {
	t.Helper()
	rec := call(t, router, http.MethodPost, "/api/v1/auth/keys", `{"name":"k","scopes":`+scopes+`}`, "", session)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint key = %d, want 201; body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Key     string `json:"key"`
		KeyInfo struct {
			ID string `json:"id"`
		} `json:"key_info"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode key: %v", err)
	}
	return resp.Key, resp.KeyInfo.ID
}

// keyWorks reports whether key still authenticates. A live key without the
// read scope gets 403 from GET /auth/me, a revoked one 401.
func keyWorks(t *testing.T, router http.Handler, key string) bool {
	t.Helper()
	code := call(t, router, http.MethodGet, "/api/v1/auth/me", "", key, nil).Code
	if code != http.StatusOK && code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("GET /auth/me = %d, want 200, 401 or 403", code)
	}
	return code != http.StatusUnauthorized
}

// storeKeyFor adds an API key with any scopes, none included, for an existing
// user. The API refuses to mint a key without scopes.
func storeKeyFor(t *testing.T, authStore *postgres.AuthStore, u model.User, scopes ...string) string {
	t.Helper()
	key, hash, prefix, err := auth.GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if _, err := authStore.CreateAPIKey(context.Background(), u, "stored", hash, prefix, append([]string{}, scopes...), nil); err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	return key
}

// TestIntegration_KeysCannotMintKeys verifies on the production router that
// only a session mints API keys: every key is refused, an admin key included.
func TestIntegration_KeysCannotMintKeys(t *testing.T) {
	router, pool, authStore := authTestRouter(t, nil)
	_, adminSession := storeSession(t, authStore, "alice", true)
	_, userSession := storeSession(t, authStore, "bob", false)
	ingestKey, _ := newKey(t, router, adminSession, `["ingest"]`)
	readKey, _ := newKey(t, router, adminSession, `["read"]`)
	adminKey, _ := newKey(t, router, adminSession, `["admin"]`)
	newKey(t, router, userSession, `["read"]`) // a non-admin session mints too

	tests := []struct {
		name, key, scopes string
	}{
		{"ingest key", ingestKey, `["ingest"]`},
		{"read key", readKey, `["read"]`},
		{"admin key", adminKey, `["admin"]`},
		{"admin key asking for a lower scope", adminKey, `["ingest"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"name":"child","scopes":` + tt.scopes + `}`
			if rec := call(t, router, http.MethodPost, "/api/v1/auth/keys", body, tt.key, nil); rec.Code != http.StatusForbidden {
				t.Errorf("POST /auth/keys = %d, want 403; body %s", rec.Code, rec.Body.String())
			}
		})
	}

	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM api_keys`).Scan(&n); err != nil {
		t.Fatalf("count keys: %v", err)
	}
	if n != 4 {
		t.Errorf("api_keys holds %d rows, want the 4 minted by sessions", n)
	}
}

// TestIntegration_KeyReadsNeedReadScope verifies on the production router that
// the account reads refuse a key without the read scope.
func TestIntegration_KeyReadsNeedReadScope(t *testing.T) {
	router, _, authStore := authTestRouter(t, nil)
	alice, session := storeSession(t, authStore, "alice", true)

	tests := []struct {
		name    string
		key     string
		session *http.Cookie
		want    int
	}{
		{"ingest key", storeKeyFor(t, authStore, alice, "ingest"), nil, http.StatusForbidden},
		{"key without scopes", storeKeyFor(t, authStore, alice), nil, http.StatusForbidden},
		{"read key", storeKeyFor(t, authStore, alice, "read"), nil, http.StatusOK},
		{"admin key", storeKeyFor(t, authStore, alice, "admin"), nil, http.StatusOK},
		{"session", "", session, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, path := range []string{"/api/v1/auth/me", "/api/v1/auth/keys"} {
				if rec := call(t, router, http.MethodGet, path, "", tt.key, tt.session); rec.Code != tt.want {
					t.Errorf("GET %s = %d, want %d", path, rec.Code, tt.want)
				}
			}
		})
	}
}

// TestIntegration_UserManagementNeedsAdminSession verifies on the production
// router that no API key manages users, and that an admin session does.
func TestIntegration_UserManagementNeedsAdminSession(t *testing.T) {
	router, pool, authStore := authTestRouter(t, nil)
	alice, adminSession := storeSession(t, authStore, "alice", true)
	bob, userSession := storeSession(t, authStore, "bob", false)
	target := "/api/v1/auth/users/" + uuidString(bob)
	routes := []struct {
		method, path, body string
		want               int // from an admin session
	}{
		{http.MethodGet, "/api/v1/auth/users", "", http.StatusOK},
		{http.MethodPost, "/api/v1/auth/users", `{"username":"dave","password":"long-enough"}`, http.StatusCreated},
		{http.MethodPatch, target + "/active", `{"active":true}`, http.StatusOK},
		{http.MethodPatch, target + "/password", `{"password":"long-enough"}`, http.StatusOK},
		{http.MethodPost, target + "/revoke-sessions", "", http.StatusOK},
	}
	refused := func(name, key string, session *http.Cookie) {
		t.Run(name, func(t *testing.T) {
			for _, r := range routes {
				path := r.path
				if session != nil {
					// A user may change their own password; see the next test.
					path = strings.Replace(path, uuidString(bob), uuidString(alice), 1)
				}
				if rec := call(t, router, r.method, path, r.body, key, session); rec.Code != http.StatusForbidden {
					t.Errorf("%s %s = %d, want 403; body %s", r.method, path, rec.Code, rec.Body.String())
				}
			}
			var n int
			if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM users`).Scan(&n); err != nil {
				t.Fatalf("count users: %v", err)
			}
			if n != 2 {
				t.Errorf("users holds %d rows after refused requests, want 2", n)
			}
		})
	}
	refused("admin key", storeKeyFor(t, authStore, alice, "admin"), nil)
	refused("non-admin session", "", userSession)

	t.Run("admin session", func(t *testing.T) {
		for _, r := range routes {
			if rec := call(t, router, r.method, r.path, r.body, "", adminSession); rec.Code != r.want {
				t.Errorf("%s %s = %d, want %d; body %s", r.method, r.path, rec.Code, r.want, rec.Body.String())
			}
		}
	})
}

// TestIntegration_UserChangesOwnPassword verifies on the production router
// that a non-admin changes their own password and nobody else's.
func TestIntegration_UserChangesOwnPassword(t *testing.T) {
	router, pool, authStore := authTestRouter(t, nil)
	hash, err := auth.HashPassword("old-password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	bob, session := storeSession(t, authStore, "bob", false)
	if _, err := pool.Exec(context.Background(), `UPDATE users SET password_hash = $2 WHERE id = $1`, bob.ID, hash); err != nil {
		t.Fatalf("set password: %v", err)
	}
	path := "/api/v1/auth/users/" + uuidString(bob) + "/password"

	if rec := call(t, router, http.MethodPatch, path, `{"current_password":"wrong-one","password":"new-password"}`, "", session); rec.Code != http.StatusForbidden {
		t.Errorf("wrong current password = %d, want 403", rec.Code)
	}
	if rec := call(t, router, http.MethodPatch, path, `{"current_password":"old-password","password":"new-password"}`, "", session); rec.Code != http.StatusOK {
		t.Fatalf("own password = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	u, err := authStore.GetUserByID(context.Background(), bob.ID.Bytes)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if err := auth.CheckPassword("new-password", u.PasswordHash); err != nil {
		t.Errorf("new password does not match the stored hash: %v", err)
	}
	if rec := call(t, router, http.MethodGet, "/api/v1/auth/me", "", "", session); rec.Code != http.StatusUnauthorized {
		t.Errorf("session after the change = %d, want 401", rec.Code)
	}
}

// uuidString formats a user's ID the way the routes take it.
func uuidString(u model.User) string {
	b := u.ID.Bytes
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// TestIntegration_ReadAndIngestKeysCannotChangeTheAccount verifies on the
// production router that read and ingest keys are refused on the account
// writes, while a session and an admin key still write.
func TestIntegration_ReadAndIngestKeysCannotChangeTheAccount(t *testing.T) {
	router, _, authStore := authTestRouter(t, nil)
	_, adminSession := storeSession(t, authStore, "alice", true)
	_, session := storeSession(t, authStore, "bob", false)
	adminKey, _ := newKey(t, router, adminSession, `["admin"]`)
	ingestKey, _ := newKey(t, router, session, `["ingest"]`)
	readKey, _ := newKey(t, router, session, `["read"]`)
	sibling, siblingID := newKey(t, router, session, `["ingest"]`)

	writes := func(scopes string) []struct{ method, path, body string } {
		return []struct{ method, path, body string }{
			{http.MethodPatch, "/api/v1/auth/me/email", `{"email":"changed@example.invalid"}`},
			{http.MethodPatch, "/api/v1/auth/me/preferences", `{"preferences":{"theme":"changed"}}`},
			{http.MethodPost, "/api/v1/auth/keys", `{"name":"child","scopes":` + scopes + `}`},
			{http.MethodDelete, "/api/v1/auth/keys/" + siblingID, ""},
			{http.MethodPost, "/api/v1/auth/sessions/revoke-all", ""},
		}
	}

	for _, k := range []struct{ name, key, scopes string }{
		{"ingest key", ingestKey, `["ingest"]`},
		{"read key", readKey, `["read"]`},
	} {
		t.Run(k.name, func(t *testing.T) {
			for _, w := range writes(k.scopes) {
				if rec := call(t, router, w.method, w.path, w.body, k.key, nil); rec.Code != http.StatusForbidden {
					t.Errorf("%s %s = %d, want 403; body %s", w.method, w.path, rec.Code, rec.Body.String())
				}
			}
		})
	}

	// The refused writes changed nothing.
	me := call(t, router, http.MethodGet, "/api/v1/auth/me", "", "", session)
	if me.Code != http.StatusOK {
		t.Fatalf("owner's session after refused writes: GET /auth/me = %d, want 200", me.Code)
	}
	if strings.Contains(me.Body.String(), "changed") {
		t.Errorf("refused writes changed the account: %s", me.Body.String())
	}
	if !keyWorks(t, router, sibling) {
		t.Error("sibling key is dead after a refused revoke")
	}

	t.Run("admin key writes", func(t *testing.T) {
		_, ownID := newKey(t, router, adminSession, `["read"]`)
		for _, w := range []struct{ method, path, body string }{
			{http.MethodPatch, "/api/v1/auth/me/email", `{"email":"alice@example.invalid"}`},
			{http.MethodPatch, "/api/v1/auth/me/preferences", `{"preferences":{"theme":"dark"}}`},
			{http.MethodDelete, "/api/v1/auth/keys/" + ownID, ""},
			{http.MethodPost, "/api/v1/auth/sessions/revoke-all", ""},
		} {
			if rec := call(t, router, w.method, w.path, w.body, adminKey, nil); rec.Code != http.StatusOK {
				t.Errorf("%s %s = %d, want 200; body %s", w.method, w.path, rec.Code, rec.Body.String())
			}
		}
		if rec := call(t, router, http.MethodGet, "/api/v1/auth/me", "", "", adminSession); rec.Code != http.StatusUnauthorized {
			t.Errorf("admin session after revoke-all by admin key: GET /auth/me = %d, want 401", rec.Code)
		}
	})

	t.Run("session writes", func(t *testing.T) {
		for _, w := range []struct{ method, path, body string }{
			{http.MethodPatch, "/api/v1/auth/me/email", `{"email":"bob@example.invalid"}`},
			{http.MethodPatch, "/api/v1/auth/me/preferences", `{"preferences":{"theme":"dark"}}`},
			{http.MethodDelete, "/api/v1/auth/keys/" + siblingID, ""},
			{http.MethodPost, "/api/v1/auth/sessions/revoke-all", ""},
		} {
			if rec := call(t, router, w.method, w.path, w.body, "", session); rec.Code != http.StatusOK {
				t.Errorf("%s %s = %d, want 200; body %s", w.method, w.path, rec.Code, rec.Body.String())
			}
		}
		if keyWorks(t, router, sibling) {
			t.Error("sibling key still works after revoke by session")
		}
		if rec := call(t, router, http.MethodGet, "/api/v1/auth/me", "", "", session); rec.Code != http.StatusUnauthorized {
			t.Errorf("session after revoke-all: GET /auth/me = %d, want 401", rec.Code)
		}
	})
}

// TestIntegration_RevokingAnotherUsersKeyNeedsAdminGrant verifies on the
// production router that revoking another user's key needs an admin session
// or an admin-scope key of an admin, and that an owner revokes their own key.
func TestIntegration_RevokingAnotherUsersKeyNeedsAdminGrant(t *testing.T) {
	router, _, authStore := authTestRouter(t, nil)
	alice, adminSession := storeSession(t, authStore, "alice", true)
	_, ownerSession := storeSession(t, authStore, "bob", false)
	ingestKey, _ := newKey(t, router, adminSession, `["ingest"]`)
	readKey, _ := newKey(t, router, adminSession, `["read"]`)
	adminKey, _ := newKey(t, router, adminSession, `["admin"]`)
	emptyKey := storeKeyFor(t, authStore, alice)
	_, nonAdminAdminKey := storeKey(t, authStore, "carol", false, "admin")

	tests := []struct {
		name    string
		key     string
		session *http.Cookie
		want    int
	}{
		{"admin-owned ingest key", ingestKey, nil, http.StatusForbidden},
		{"admin-owned read key", readKey, nil, http.StatusForbidden},
		{"admin-owned key with no scopes", emptyKey, nil, http.StatusForbidden},
		{"admin-scope key of a non-admin owner", nonAdminAdminKey, nil, http.StatusForbidden},
		{"admin session", "", adminSession, http.StatusOK},
		{"admin-owned admin key", adminKey, nil, http.StatusOK},
		{"owner's session on the owner's key", "", ownerSession, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, targetID := newKey(t, router, ownerSession, `["ingest"]`)
			rec := call(t, router, http.MethodDelete, "/api/v1/auth/keys/"+targetID, "", tt.key, tt.session)
			if rec.Code != tt.want {
				t.Fatalf("DELETE /auth/keys/{id} = %d, want %d; body %s", rec.Code, tt.want, rec.Body.String())
			}
			if got, want := keyWorks(t, router, target), tt.want != http.StatusOK; got != want {
				t.Errorf("target key works afterwards = %v, want %v", got, want)
			}
		})
	}
}
