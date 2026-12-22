package handler

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A query stopped by the route's timeout has to leave a trace in the log. A
// client that hung up does not.
func TestIsClientGone_LogsTimeout(t *testing.T) {
	var logs bytes.Buffer
	base := context.WithValue(context.Background(), ctxKeyLogger{}, slog.New(slog.NewTextHandler(&logs, nil)))
	req := func(ctx context.Context) *http.Request {
		return httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/hosts", nil)
	}

	gone, cancel := context.WithCancel(base)
	cancel()
	if isClientGone(req(base)) || !isClientGone(req(gone)) || logs.Len() != 0 {
		t.Fatalf("canceled request: logged %q", logs.String())
	}

	late, cancel := context.WithDeadline(base, time.Now().Add(-time.Second))
	defer cancel()
	if !isClientGone(req(late)) || !strings.Contains(logs.String(), "path=/api/v1/hosts") {
		t.Errorf("timed out request: logged %q", logs.String())
	}
}
