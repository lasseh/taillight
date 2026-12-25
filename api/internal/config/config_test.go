package config

import (
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		input string
		want  slog.Level
	}{
		{input: "debug", want: slog.LevelDebug},
		{input: "DEBUG", want: slog.LevelDebug},
		{input: "info", want: slog.LevelInfo},
		{input: "INFO", want: slog.LevelInfo},
		{input: "warn", want: slog.LevelWarn},
		{input: "warning", want: slog.LevelWarn},
		{input: "WARNING", want: slog.LevelWarn},
		{input: "error", want: slog.LevelError},
		{input: "ERROR", want: slog.LevelError},
		{input: "", want: slog.LevelInfo},
		{input: "unknown", want: slog.LevelInfo},
		{input: "trace", want: slog.LevelInfo},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := parseLogLevel(tt.input)
			if got != tt.want {
				t.Errorf("parseLogLevel(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestLoadDefaults(t *testing.T) {
	// Load with no config file — should use all defaults.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, ":8080")
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, slog.LevelInfo)
	}
	if cfg.OTLPMinLevel != slog.LevelInfo {
		t.Errorf("OTLPMinLevel = %v, want %v", cfg.OTLPMinLevel, slog.LevelInfo)
	}
	if cfg.DBMaxConns != 30 {
		t.Errorf("DBMaxConns = %d, want %d", cfg.DBMaxConns, 30)
	}
	if cfg.DBMinConns != 2 {
		t.Errorf("DBMinConns = %d, want %d", cfg.DBMinConns, 2)
	}
	if cfg.DBReadMaxConns != 20 {
		t.Errorf("DBReadMaxConns = %d, want %d", cfg.DBReadMaxConns, 20)
	}
	if !cfg.AuthEnabled {
		t.Error("AuthEnabled should be true by default")
	}
	if !cfg.AuthReadEndpoints {
		t.Error("AuthReadEndpoints should be true by default")
	}
	if cfg.NotificationBufferSize != 1024 {
		t.Errorf("NotificationBufferSize = %d, want %d", cfg.NotificationBufferSize, 1024)
	}
	if cfg.NotificationWorkers != 4 {
		t.Errorf("NotificationWorkers = %d, want %d", cfg.NotificationWorkers, 4)
	}
	if cfg.MetricsAddr != "" {
		t.Errorf("MetricsAddr = %q, want empty", cfg.MetricsAddr)
	}
	if cfg.LogShipper.Enabled {
		t.Error("LogShipper.Enabled should be false by default")
	}
	if cfg.LogShipper.Service != "taillight" {
		t.Errorf("LogShipper.Service = %q, want %q", cfg.LogShipper.Service, "taillight")
	}
	if cfg.Analysis.Enabled {
		t.Error("Analysis.Enabled should be false by default")
	}
	if cfg.Analysis.Model != "gpt-oss:20b" {
		t.Errorf("Analysis.Model = %q, want %q", cfg.Analysis.Model, "gpt-oss:20b")
	}
	if cfg.Analysis.Temperature != 0.3 {
		t.Errorf("Analysis.Temperature = %f, want %f", cfg.Analysis.Temperature, 0.3)
	}
	if cfg.Analysis.NumCtx != 32768 {
		t.Errorf("Analysis.NumCtx = %d, want %d", cfg.Analysis.NumCtx, 32768)
	}
	if cfg.Analysis.OllamaTimeout != 2*time.Hour {
		t.Errorf("Analysis.OllamaTimeout = %s, want 2h", cfg.Analysis.OllamaTimeout)
	}
	if cfg.Analysis.RunTimeout != 4*time.Hour {
		t.Errorf("Analysis.RunTimeout = %s, want 4h", cfg.Analysis.RunTimeout)
	}
	// Applog caps carry no config defaults; zero means the analyzer's own.
	if cfg.Analysis.AppLog.RankedServices != 0 {
		t.Errorf("Analysis.AppLog.RankedServices = %d, want 0 (analyzer default applies)", cfg.Analysis.AppLog.RankedServices)
	}
	if cfg.Notification.Enabled {
		t.Error("Notification.Enabled should be false by default")
	}
	if cfg.Notification.DispatchWorkers != 4 {
		t.Errorf("Notification.DispatchWorkers = %d, want %d", cfg.Notification.DispatchWorkers, 4)
	}
	if cfg.Notification.DispatchBuffer != 1024 {
		t.Errorf("Notification.DispatchBuffer = %d, want %d", cfg.Notification.DispatchBuffer, 1024)
	}
	if cfg.Notification.DefaultSilence != 5*time.Minute {
		t.Errorf("Notification.DefaultSilence = %v, want %v", cfg.Notification.DefaultSilence, 5*time.Minute)
	}
	if cfg.Notification.DefaultSilenceMax != 15*time.Minute {
		t.Errorf("Notification.DefaultSilenceMax = %v, want %v", cfg.Notification.DefaultSilenceMax, 15*time.Minute)
	}
	if cfg.Notification.DefaultCoalesce != 0 {
		t.Errorf("Notification.DefaultCoalesce = %v, want 0", cfg.Notification.DefaultCoalesce)
	}
	if cfg.Notification.SendTimeout != 10*time.Second {
		t.Errorf("Notification.SendTimeout = %v, want %v", cfg.Notification.SendTimeout, 10*time.Second)
	}
}

// TestLoadTrustedProxies verifies trusted_proxies entries parse as CIDRs,
// bare IPs (normalized to single-address prefixes) or host names, and that an
// invalid entry fails Load.
func TestLoadTrustedProxies(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "config.yml")
	yml := "trusted_proxies:\n  - \"172.18.0.0/16\"\n  - \"127.0.0.1\"\n  - frontend\n  - proxy-1.example.com\n"
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("172.18.0.0/16"),
		netip.MustParsePrefix("127.0.0.1/32"),
	}
	if !slices.Equal(cfg.TrustedProxies, want) {
		t.Errorf("TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
	}

	if want := []string{"frontend", "proxy-1.example.com"}; !slices.Equal(cfg.TrustedProxyHosts, want) {
		t.Errorf("TrustedProxyHosts = %v, want %v", cfg.TrustedProxyHosts, want)
	}

	for _, entry := range []string{"172.18.0.0/99", "172.18.0", "172.18.0.256", "a,b", "frontend/16", "http://frontend"} {
		bad := filepath.Join(dir, "bad.yml")
		if err := os.WriteFile(bad, []byte("trusted_proxies:\n  - \""+entry+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(bad); err == nil {
			t.Errorf("Load() with trusted_proxies entry %q should fail", entry)
		}
	}
}

// TestLoadEnvRealIPHeaderNeedsTrustedProxies verifies a REAL_IP_HEADER set in
// the environment stops Load unless trusted proxies come from the environment
// or the config file, while a header set only in the config file still loads
// without them. Both variables are always set, empty as compose passes them
// when .env leaves them unset.
func TestLoadEnvRealIPHeaderNeedsTrustedProxies(t *testing.T) {
	tests := []struct {
		name        string
		envHeader   string
		envProxies  string
		yml         string
		wantHeader  string
		wantProxies []netip.Prefix
		wantErr     bool
	}{
		{
			name:      "env header without proxies",
			envHeader: "X-Real-IP",
			yml:       "log_level: info\n",
			wantErr:   true,
		},
		{
			name:        "env header with env proxies",
			envHeader:   "X-Real-IP",
			envProxies:  "172.18.0.0/16",
			yml:         "log_level: info\n",
			wantHeader:  "X-Real-IP",
			wantProxies: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")},
		},
		{
			name:        "env header with file proxies",
			envHeader:   "X-Real-IP",
			yml:         "trusted_proxies:\n  - \"10.1.0.0/16\"\n",
			wantHeader:  "X-Real-IP",
			wantProxies: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
		},
		{
			name:       "file header without proxies",
			yml:        "real_ip_header: X-Real-IP\n",
			wantHeader: "X-Real-IP",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("REAL_IP_HEADER", tt.envHeader)
			t.Setenv("TRUSTED_PROXIES", tt.envProxies)
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(tt.yml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
					t.Fatalf("Load() error = %v, want one naming TRUSTED_PROXIES", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.RealIPHeader != tt.wantHeader {
				t.Errorf("RealIPHeader = %q, want %q", cfg.RealIPHeader, tt.wantHeader)
			}
			if !slices.Equal(cfg.TrustedProxies, tt.wantProxies) {
				t.Errorf("TrustedProxies = %v, want %v", cfg.TrustedProxies, tt.wantProxies)
			}
		})
	}
}

func TestLoadEnvOverride(t *testing.T) {
	t.Setenv("LISTEN_ADDR", ":9090")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("OTLP_MIN_LEVEL", "warn")
	t.Setenv("AUTH_ENABLED", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ListenAddr != ":9090" {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, ":9090")
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, slog.LevelDebug)
	}
	if cfg.OTLPMinLevel != slog.LevelWarn {
		t.Errorf("OTLPMinLevel = %v, want %v", cfg.OTLPMinLevel, slog.LevelWarn)
	}
	if cfg.AuthEnabled {
		t.Error("AuthEnabled should be false after env override")
	}
}

// boolKeys is every boolean key Load reads.
var boolKeys = []string{
	"auth_enabled", "auth_read_endpoints", "demo_mode", "cookie_secure",
	"logshipper.enabled", "analysis.enabled", "notification.enabled",
	"ldap.enabled", "ldap.starttls", "ldap.tls_skip_verify",
	"oidc.enabled", "oidc.email_verified_required",
	"smtp.tls", "netbox.enabled", "netbox.tls_skip_verify",
}

// envName is the environment variable Load reads for a dotted config key.
func envName(key string) string {
	return strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// TestLoadBoolFromEnv verifies AUTH_ENABLED takes the strconv.ParseBool
// spellings and that any other value stops Load instead of reading as false.
func TestLoadBoolFromEnv(t *testing.T) {
	tests := []struct {
		value   string
		want    bool
		wantErr bool
	}{
		{value: "true", want: true},
		{value: "True", want: true},
		{value: "TRUE", want: true},
		{value: "t", want: true},
		{value: "1", want: true},
		{value: "false", want: false},
		{value: "False", want: false},
		{value: "f", want: false},
		{value: "0", want: false},
		{value: "", want: true}, // An empty variable is ignored, so the default applies.
		{value: "yes", wantErr: true},
		{value: "on", wantErr: true},
		{value: "Y", wantErr: true},
		{value: "enabled", wantErr: true},
		{value: "ture", wantErr: true},
		{value: "true ", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(strconv.Quote(tt.value), func(t *testing.T) {
			t.Setenv("AUTH_ENABLED", tt.value)
			cfg, err := Load()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() with AUTH_ENABLED=%q: want error, got AuthEnabled=%v", tt.value, cfg.AuthEnabled)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() with AUTH_ENABLED=%q: %v", tt.value, err)
			}
			if cfg.AuthEnabled != tt.want {
				t.Errorf("AuthEnabled = %v, want %v", cfg.AuthEnabled, tt.want)
			}
		})
	}
}

// TestLoadBoolFromFile verifies a boolean in the config file parses the same
// way: true, false and an absent key load, and a value such as on stops Load.
func TestLoadBoolFromFile(t *testing.T) {
	t.Setenv("AUTH_READ_ENDPOINTS", "") // Ignored when empty, so the file value applies.
	tests := []struct {
		name    string
		yml     string
		want    bool
		wantErr bool
	}{
		{name: "true", yml: "auth_read_endpoints: true\n", want: true},
		{name: "false", yml: "auth_read_endpoints: false\n", want: false},
		{name: "absent", yml: "log_level: info\n", want: true},
		{name: "on", yml: "auth_read_endpoints: on\n", wantErr: true},
		{name: "yes", yml: "auth_read_endpoints: yes\n", wantErr: true},
		{name: "quoted true", yml: "auth_read_endpoints: \"true\"\n", want: true},
		{name: "empty string", yml: "auth_read_endpoints: \"\"\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(tt.yml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() with %q: want error, got AuthReadEndpoints=%v", tt.yml, cfg.AuthReadEndpoints)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() with %q: %v", tt.yml, err)
			}
			if cfg.AuthReadEndpoints != tt.want {
				t.Errorf("AuthReadEndpoints = %v, want %v", cfg.AuthReadEndpoints, tt.want)
			}
		})
	}
}

// TestLoadRejectsUnparsableBoolForEveryKey verifies every boolean key refuses
// a value strconv.ParseBool rejects, from the environment and from the file,
// and that the error names the key.
func TestLoadRejectsUnparsableBoolForEveryKey(t *testing.T) {
	for _, key := range boolKeys {
		t.Run(key, func(t *testing.T) {
			t.Setenv(envName(key), "yes")
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("Load() with %s=yes: error = %v, want one naming %s", envName(key), err, key)
			}

			t.Setenv(envName(key), "")
			yml := key + ": on\n"
			if section, name, nested := strings.Cut(key, "."); nested {
				yml = section + ":\n  " + name + ": on\n"
			}
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("Load() with %q in the file: error = %v, want one naming %s", yml, err, key)
			}
		})
	}
}

// TestLoadNumbersAndDurations verifies a number or duration that does not
// parse stops Load with an error naming the key. Such a retention value used to
// load as 1 day, which startup then applied as the delete policy.
func TestLoadNumbersAndDurations(t *testing.T) {
	const days, timeout = "retention.netlog_days", "notification.send_timeout"
	tests := []struct {
		key, value string
		wantErr    bool
	}{
		{key: days, value: "960"},
		{key: days, value: `"960"`},
		{key: days, value: "180d", wantErr: true},
		{key: days, value: "6 months", wantErr: true},
		{key: days, value: "0", wantErr: true},
		{key: days, value: "-5", wantErr: true},
		{key: days, value: `""`, wantErr: true},
		{key: timeout, value: "1m30s"},
		{key: timeout, value: "10", wantErr: true},
		{key: timeout, value: "10sec", wantErr: true},
		{key: timeout, value: "-10s", wantErr: true},
		{key: timeout, value: "0", wantErr: true},
		{key: "notification.rule_refresh_interval", value: "0s", wantErr: true},
		{key: "notification.default_coalesce", value: "0"},
		{key: "logshipper.batch_size", value: "many", wantErr: true},
		{key: "db_max_conns", value: "ten", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			yml := tt.key + ": " + tt.value + "\n"
			section, name, nested := strings.Cut(tt.key, ".")
			if nested {
				yml = section + ":\n  " + name + ": " + tt.value + "\n"
			} else {
				name = section
			}
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Load() with %q: %v", yml, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("Load() with %q: error = %v, want one naming %s", yml, err, name)
			}
		})
	}

	t.Run("from the environment", func(t *testing.T) {
		t.Setenv("RETENTION_NETLOG_DAYS", "180d")
		if cfg, err := Load(); err == nil {
			t.Errorf("RETENTION_NETLOG_DAYS=180d loaded as %d days, want an error", cfg.Retention.NetlogDays)
		}
	})
}

// TestLoadNestedSecretEnvOverride verifies dotted secret keys are overridable
// via their flat env vars, as the docs/config example promise (audit S4).
func TestLoadNestedSecretEnvOverride(t *testing.T) {
	t.Setenv("SMTP_PASSWORD", "smtp-secret")
	t.Setenv("NETBOX_TOKEN", "netbox-secret")
	t.Setenv("LDAP_BIND_PASSWORD", "ldap-secret")
	t.Setenv("LOGSHIPPER_API_KEY", "shipper-secret")
	t.Setenv("SMTP_USERNAME", "smtp-user")
	t.Setenv("OIDC_CLIENT_SECRET", "oidc-secret")
	t.Setenv("ANALYSIS_API_KEY", "analysis-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	cases := map[string]string{
		"smtp.password":      cfg.SMTP.Password,
		"netbox.token":       cfg.Netbox.Token,
		"ldap.bind_password": cfg.LDAP.BindPassword,
		"logshipper.api_key": cfg.LogShipper.APIKey,
		"smtp.username":      cfg.SMTP.Username,
		"oidc.client_secret": cfg.OIDC.ClientSecret,
		"analysis.api_key":   cfg.Analysis.APIKey,
	}
	want := map[string]string{
		"smtp.password":      "smtp-secret",
		"netbox.token":       "netbox-secret",
		"ldap.bind_password": "ldap-secret",
		"logshipper.api_key": "shipper-secret",
		"smtp.username":      "smtp-user",
		"oidc.client_secret": "oidc-secret",
		"analysis.api_key":   "analysis-secret",
	}
	for key, got := range cases {
		if got != want[key] {
			t.Errorf("%s = %q, want %q (env override not applied)", key, got, want[key])
		}
	}
}
