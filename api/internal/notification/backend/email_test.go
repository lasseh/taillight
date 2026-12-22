package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/internal/notification"
)

// discardLogger returns a logger that writes to io.Discard.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestEmailValidate(t *testing.T) {
	e := NewEmail(EmailGlobalConfig{}, discardLogger())

	tests := []struct {
		name    string
		config  emailConfig
		wantErr string
	}{
		{
			name:    "valid single address",
			config:  emailConfig{To: []string{"user@example.com"}},
			wantErr: "",
		},
		{
			name:    "valid multiple addresses",
			config:  emailConfig{To: []string{"a@example.com", "b@example.com"}},
			wantErr: "",
		},
		{
			name:    "empty to list",
			config:  emailConfig{To: []string{}},
			wantErr: "to is required",
		},
		{
			name:    "nil to list",
			config:  emailConfig{},
			wantErr: "to is required",
		},
		{
			name:    "invalid address",
			config:  emailConfig{To: []string{"not-an-email"}},
			wantErr: "invalid email address",
		},
		{
			name:    "mixed valid and invalid",
			config:  emailConfig{To: []string{"ok@example.com", "bad"}},
			wantErr: "invalid email address",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, _ := json.Marshal(tt.config)
			ch := notification.Channel{Config: raw}
			err := e.Validate(ch)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestEmailValidateInvalidJSON(t *testing.T) {
	e := NewEmail(EmailGlobalConfig{}, discardLogger())
	ch := notification.Channel{Config: json.RawMessage(`{invalid`)}
	err := e.Validate(ch)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.Contains(err.Error(), "invalid email config") {
		t.Fatalf("expected 'invalid email config' error, got %q", err.Error())
	}
}

func TestBuildEmailSubject(t *testing.T) {
	tests := []struct {
		name     string
		tmpl     string
		payload  notification.Payload
		expected string
	}{
		{
			name: "custom template literal",
			tmpl: "Custom Alert",
			payload: notification.Payload{
				SrvlogEvent: &model.SrvlogEvent{Hostname: "web01", Severity: 3},
			},
			expected: "Custom Alert",
		},
		{
			name: "custom template interpolated",
			tmpl: "Alert: {{.RuleName}} on {{.SrvlogEvent.Hostname}}",
			payload: notification.Payload{
				RuleName:    "disk-full",
				SrvlogEvent: &model.SrvlogEvent{Hostname: "web01", Severity: 3},
			},
			expected: "Alert: disk-full on web01",
		},
		{
			name: "srvlog event",
			tmpl: "",
			payload: notification.Payload{
				SrvlogEvent: &model.SrvlogEvent{Hostname: "web01", Severity: 3},
			},
			expected: "[Taillight] web01 - ERR",
		},
		{
			name: "applog event",
			tmpl: "",
			payload: notification.Payload{
				AppLogEvent: &model.AppLogEvent{Service: "billing", Host: "api01", Level: "WARN"},
			},
			expected: "[Taillight] billing api01 - WARN",
		},
		{
			name:     "no event",
			tmpl:     "",
			payload:  notification.Payload{},
			expected: "[Taillight] Notification",
		},
		{
			name: "analysis report",
			tmpl: "",
			payload: notification.Payload{
				AnalysisReport: &model.AnalysisReport{
					PromptMode: "daily",
					PeriodEnd:  time.Date(2026, 5, 22, 13, 15, 0, 0, time.UTC),
				},
			},
			expected: "[Taillight] Daily Operations Briefing — 2026-05-22",
		},
		{
			name: "applog analysis report",
			tmpl: "",
			payload: notification.Payload{
				AnalysisReport: &model.AnalysisReport{
					Feed:       model.AnalysisFeedApplog,
					PromptMode: "daily",
					PeriodEnd:  time.Date(2026, 9, 2, 6, 0, 0, 0, time.UTC),
				},
			},
			expected: "[Taillight] Daily Application Log Briefing — 2026-09-02",
		},
		{
			name: "applog incident report",
			tmpl: "",
			payload: notification.Payload{
				AnalysisReport: &model.AnalysisReport{
					Feed:       model.AnalysisFeedApplog,
					PromptMode: "incident",
					PeriodEnd:  time.Date(2026, 9, 2, 6, 0, 0, 0, time.UTC),
				},
			},
			expected: "[Taillight] Application Log Incident Briefing — 2026-09-02",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildEmailSubject(tt.tmpl, tt.payload)
			if got != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestBuildEmailBody(t *testing.T) {
	p := notification.Payload{
		Kind:     notification.EventKindSrvlog,
		RuleName: "test-rule",
		SrvlogEvent: &model.SrvlogEvent{
			Hostname: "web01",
			Severity: 3,
			Message:  "something went wrong",
		},
		EventCount: 1,
		Timestamp:  time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
	}

	body := buildEmailBody(p)

	// Check that the body contains expected elements.
	checks := []string{
		"web01 - ERR",
		"something went wrong",
		"test-rule",
		"#E67E22", // orange for severity 3
		"2025-01-15T10:30:00Z",
	}
	for _, check := range checks {
		if !strings.Contains(body, check) {
			t.Errorf("expected body to contain %q", check)
		}
	}
}

func TestBuildEmailBodyDigest(t *testing.T) {
	p := notification.Payload{
		Kind:     notification.EventKindSrvlog,
		RuleName: "test-rule",
		IsDigest: true,
		SrvlogEvent: &model.SrvlogEvent{
			Hostname: "web01",
			Severity: 2,
			Message:  "critical error",
		},
		EventCount: 42,
		Window:     5 * time.Minute,
		Timestamp:  time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
	}

	body := buildEmailBody(p)

	checks := []string{
		"web01 - CRIT (digest)",
		"42 more events",
		"5 minutes",
		"#E74C3C", // red for severity 2
	}
	for _, check := range checks {
		if !strings.Contains(body, check) {
			t.Errorf("expected body to contain %q", check)
		}
	}
}

func TestBuildEmailAnalysisReport(t *testing.T) {
	completed := time.Date(2026, 5, 22, 13, 16, 0, 0, time.UTC)
	r := &model.AnalysisReport{
		Slug:        "netlog-incident-2026-05-22-1315",
		Feed:        "netlog",
		PromptMode:  "incident",
		Hosts:       []string{"s-vts-ep-1", "s-vts-ep-2"},
		Model:       "gpt-oss:20b",
		PeriodStart: time.Date(2026, 5, 22, 10, 15, 0, 0, time.UTC),
		PeriodEnd:   time.Date(2026, 5, 22, 13, 15, 0, 0, time.UTC),
		Report: "# Incident Briefing — 2026-05-22 → 2026-05-22\n" +
			"_Period: 2026-05-22 10:15 UTC – 2026-05-22 13:15 UTC_\n\n" +
			"## Verdict\n\n" +
			"CONTAIN — `RTPERF_CPU_THRESHOLD_EXCEEDED` spike on s-vts-ep-1 at 12:05 and 12:35.\n\n" +
			"## Correlations\n\n" +
			"| Signature | Count | Hosts |\n|---|---|---|\n| cpu_threshold | 37 | s-vts-ep-1 |\n",
		CompletedAt: &completed,
		CreatedAt:   time.Date(2026, 5, 22, 13, 15, 30, 0, time.UTC),
	}
	body := buildEmailAnalysisReport(r)

	// Metadata strip and slug pointer must be present.
	checks := []string{
		"netlog-incident-2026-05-22-1315",
		"gpt-oss:20b",
		"s-vts-ep-1, s-vts-ep-2",
		"taillight-report",                           // styled report container class
		`<h1>Incident Briefing`,                      // goldmark rendered the analyzer-prepended title
		`<h2>Verdict</h2>`,                           // section heading came through
		`<code>RTPERF_CPU_THRESHOLD_EXCEEDED</code>`, // inline code chip
		`<table>`, // pipe table rendered (GFM extension on)
	}
	for _, check := range checks {
		if !strings.Contains(body, check) {
			t.Errorf("expected body to contain %q", check)
		}
	}

	// Opt-in visual preview: write the rendered body to /tmp so a maintainer
	// can open it in a browser and eyeball the formatting. Off by default so
	// `go test ./...` stays read-only.
	if path := os.Getenv("TAILLIGHT_EMAIL_PREVIEW_PATH"); path != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Logf("preview write failed: %v", err)
		} else {
			t.Logf("wrote email preview to %s", path)
		}
	}
}

func TestBuildMIMEMessage(t *testing.T) {
	msg := buildMIMEMessage("from@example.com", []string{"to@example.com"}, "Test Subject", "<p>body</p>")
	s := string(msg)

	checks := []string{
		"From: from@example.com\r\n",
		"To: to@example.com\r\n",
		"Subject: Test Subject\r\n",
		"MIME-Version: 1.0\r\n",
		"Content-Type: text/html; charset=UTF-8\r\n",
		"<p>body</p>",
	}
	for _, check := range checks {
		if !strings.Contains(s, check) {
			t.Errorf("expected MIME message to contain %q", check)
		}
	}
}

func TestSendSMTPStalledServer(t *testing.T) {
	// A server that completes the TCP handshake but never sends the SMTP
	// greeting. Without a conn deadline, sendSMTP would block here forever.
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		ln.Close() //nolint:errcheck // Test listener cleanup.
	})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // Test connection cleanup.
		// Stall: drain without responding until the client hangs up.
		io.Copy(io.Discard, conn) //nolint:errcheck // Drain result is irrelevant.
	}()

	addr := ln.Addr().(*net.TCPAddr)
	e := NewEmail(EmailGlobalConfig{
		Host: "127.0.0.1",
		Port: addr.Port,
		From: "from@example.com",
	}, discardLogger())

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	err = e.sendSMTP(ctx, []string{"to@example.com"}, []byte("test message"))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error from stalled SMTP server")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("sendSMTP took %v; expected it to fail within the context deadline", elapsed)
	}
}

func TestSmtpAuth(t *testing.T) {
	tests := []struct {
		name     string
		authType string
		username string
		wantNil  bool
		wantErr  bool
	}{
		{name: "plain", authType: "plain", username: "user", wantNil: false},
		{name: "crammd5", authType: "crammd5", username: "user", wantNil: false},
		{name: "empty", authType: "", username: "user", wantNil: true},
		{name: "none", authType: "none", username: "user", wantNil: true},
		{name: "unsupported", authType: "oauth2", username: "user", wantErr: true},
		// An anonymous relay (no username) must never see an AUTH command, even
		// though auth_type defaults to "plain" — net/smtp would send it blindly
		// and the relay would reject the send with 5xx before MAIL FROM.
		{name: "plain default without username", authType: "plain", username: "", wantNil: true},
		{name: "crammd5 without username", authType: "crammd5", username: "", wantNil: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &Email{cfg: EmailGlobalConfig{
				AuthType: tt.authType,
				Host:     "smtp.example.com",
				Username: tt.username,
				Password: "pass",
			}}
			auth, err := e.smtpAuth()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantNil && auth != nil {
				t.Fatal("expected nil auth")
			}
			if !tt.wantNil && auth == nil {
				t.Fatal("expected non-nil auth")
			}
		})
	}
}

// fakeSMTP serves one SMTP conversation on a loopback listener, answering
// every command with 250 (354 for DATA) and the end of the message with
// dataReply. It returns the listener's port.
func fakeSMTP(t *testing.T, dataReply string) int {
	t.Helper()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		ln.Close() //nolint:errcheck // Test listener cleanup.
	})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // Test connection cleanup.
		tp := textproto.NewConn(conn)
		tp.PrintfLine("220 fake ready") //nolint:errcheck // Test server.
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			switch cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0]); cmd {
			case "DATA":
				tp.PrintfLine("354 go ahead") //nolint:errcheck // Test server.
				if _, err := tp.ReadDotLines(); err != nil {
					return
				}
				tp.PrintfLine("%s", dataReply) //nolint:errcheck // Test server.
			case "QUIT":
				tp.PrintfLine("221 bye") //nolint:errcheck // Test server.
				return
			default:
				tp.PrintfLine("250 ok") //nolint:errcheck // Test server.
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// A permanent refusal at the end of DATA is about the message, so it is
// reported as a refused payload; a temporary one still counts as a failure.
func TestSendSMTPDataReply(t *testing.T) {
	tests := []struct {
		reply    string
		rejected bool
	}{
		{"554 5.7.1 message content rejected", true},
		{"552 5.3.4 message too big", true},
		{"451 4.3.0 try again later", false},
	}
	for _, tt := range tests {
		t.Run(tt.reply[:3], func(t *testing.T) {
			e := NewEmail(EmailGlobalConfig{Host: "127.0.0.1", Port: fakeSMTP(t, tt.reply), From: "from@example.com"}, discardLogger())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := e.sendSMTP(ctx, []string{"to@example.com"}, []byte("Subject: x\r\n\r\nbody\r\n"))
			if err == nil {
				t.Fatal("sendSMTP succeeded, want an error")
			}
			if got := errors.Is(err, notification.ErrPayloadRejected); got != tt.rejected {
				t.Errorf("errors.Is(%v, ErrPayloadRejected) = %v, want %v", err, got, tt.rejected)
			}
		})
	}
}
