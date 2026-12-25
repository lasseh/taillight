package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lasseh/taillight/internal/config"
)

// TestCrossOriginWrites: with auth enabled, a browser's write from another
// origin is refused before the session cookie is looked at. The accepted ones
// carry no valid credential, so they end in 401.
func TestCrossOriginWrites(t *testing.T) {
	const (
		host    = "taillight.example.com"
		refused = http.StatusForbidden
		passed  = http.StatusUnauthorized
	)
	listed := []string{"https://ui.example.com", "https://*.ui.example.com"}
	cookie := "tl_session=x"

	tests := []struct {
		name    string
		origins []string
		host    string
		headers map[string]string
		want    int
	}{
		{"another host under the domain", listed, host, map[string]string{"Origin": "https://blog.example.com", "Sec-Fetch-Site": "same-site"}, refused},
		{"with cookie and token", listed, host, map[string]string{"Origin": "https://blog.example.com", "Sec-Fetch-Site": "same-site", "Cookie": cookie, "Authorization": "Bearer x"}, refused},
		{"with basic auth", listed, host, map[string]string{"Origin": "https://blog.example.com", "Sec-Fetch-Site": "same-site", "Authorization": "Basic eDp5"}, refused},
		{"another site", listed, host, map[string]string{"Origin": "https://example.net", "Sec-Fetch-Site": "cross-site"}, refused},
		{"no origin", listed, host, map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, refused},
		{"any origin allowed", []string{"*"}, host, map[string]string{"Origin": "https://example.net", "Sec-Fetch-Site": "cross-site"}, refused},
		{"another port over http", listed, host + ":3000", map[string]string{"Origin": "http://" + host + ":8000"}, refused},
		{"proxy drops the port", listed, host, map[string]string{"Origin": "http://" + host + ":3000"}, refused},

		{"own page", listed, host, map[string]string{"Origin": "https://" + host, "Sec-Fetch-Site": "same-origin"}, passed},
		{"own page over http", listed, host + ":3000", map[string]string{"Origin": "http://" + host + ":3000"}, passed},
		{"listed origin", listed, host, map[string]string{"Origin": "https://ui.example.com", "Sec-Fetch-Site": "same-site"}, passed},
		{"origin of a listed pattern", listed, host, map[string]string{"Origin": "https://a.ui.example.com", "Sec-Fetch-Site": "same-site"}, passed},
		{"token from any origin", []string{"*"}, host, map[string]string{"Origin": "https://example.net", "Sec-Fetch-Site": "cross-site", "Authorization": "Bearer x"}, passed},
		{"not a browser", listed, host, nil, passed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := buildRouter(config.Config{AuthEnabled: true, CORSAllowedOrigins: tt.origins})
			// A route that asks for credentials, and with no cookie or key the
			// stub stores are never reached.
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/users", strings.NewReader("{}"))
			req.Host = tt.host
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d; body %s", rec.Code, tt.want, rec.Body)
			}
			if tt.want == refused && !strings.Contains(rec.Body.String(), "cross_origin") {
				t.Errorf("body = %s, want the code cross_origin", rec.Body)
			}
		})
	}
}
