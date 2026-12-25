// Package config provides application configuration from a YAML file.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/lasseh/taillight/internal/ldap"
	"github.com/lasseh/taillight/internal/netbox"
	"github.com/lasseh/taillight/internal/notification"
	"github.com/lasseh/taillight/internal/notification/backend"
	oidcauth "github.com/lasseh/taillight/internal/oidc"
)

// Config holds application configuration.
type Config struct {
	DatabaseURL            string
	ListenAddr             string
	MetricsAddr            string // Separate metrics server address (empty = disabled).
	LogLevel               slog.Level
	OTLPMinLevel           slog.Level // Minimum level exported over OTLP when an endpoint is set (default: info).
	DBMaxConns             int32
	DBMinConns             int32
	DBReadMaxConns         int32          // Size of the separate pool that serves log reads (lists, stats, exports, SSE backfill).
	CORSAllowedOrigins     []string       // Empty means allow all origins (dev mode).
	AuthEnabled            bool           // When false, all endpoints are public (no login required).
	AuthReadEndpoints      bool           // When true, read endpoints also require authentication.
	DemoMode               bool           // When true, all write endpoints return 403 Forbidden.
	CookieSecure           bool           // When true, force Secure flag on session cookies regardless of X-Forwarded-Proto.
	RealIPHeader           string         // Trusted single-IP header the reverse proxy overwrites (e.g. "X-Real-IP"). Empty = trust only the TCP peer (no proxy).
	TrustedProxies         []netip.Prefix // CIDRs (or bare IPs) of proxies allowed to set RealIPHeader. Empty, with TrustedProxyHosts empty too = header trusted from any peer.
	TrustedProxyHosts      []string       // Host names of such proxies, for addresses that change, e.g. a compose service.
	NotificationBufferSize int            // LISTEN/NOTIFY channel buffer size (0 = default 1024).
	NotificationWorkers    int            // Number of goroutines consuming LISTEN/NOTIFY events (0 = default 4).
	JuniperRefPath         string         // Directory containing Juniper syslog reference XLSX files for startup auto-import. Empty disables.
	LogShipper             LogShipperConfig
	Analysis               AnalysisConfig
	Notification           notification.Config
	Retention              RetentionConfig
	SMTP                   backend.EmailGlobalConfig
	LDAP                   LDAPConfig
	OIDC                   OIDCConfig
	Netbox                 NetboxConfig
}

// Sections that configure one package embed that package's own Config, so a
// new setting is a field there plus its viper key below, with no mirror
// struct or copy at the call site.

// LDAPConfig configures LDAP authentication (e.g. Active Directory or FreeIPA).
// When enabled, login attempts are first verified against the LDAP directory.
// Users authenticated via LDAP are synced to the local database for session
// and API key support. Local bcrypt auth continues to work for local users.
type LDAPConfig struct {
	Enabled bool
	ldap.Config
}

// OIDCConfig configures OIDC single sign-on against one external identity
// provider (Authorization Code + PKCE). Endpoints are resolved via OIDC
// discovery from the issuer URL. Users are provisioned on first login, keyed
// on the (issuer, subject) claim pair, and carry no local password.
type OIDCConfig struct {
	Enabled bool
	oidcauth.Config
}

// Validate returns an error when OIDC is enabled with an incomplete
// configuration, so a half-configured deployment fails at startup instead of
// at first login.
func (c OIDCConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	missing := []string{}
	if c.IssuerURL == "" {
		missing = append(missing, "oidc.issuer_url")
	}
	if c.ClientID == "" {
		missing = append(missing, "oidc.client_id")
	}
	if c.ClientSecret == "" {
		missing = append(missing, "oidc.client_secret")
	}
	if c.RedirectURL == "" {
		missing = append(missing, "oidc.redirect_url")
	}
	if len(missing) > 0 {
		return fmt.Errorf("oidc.enabled is true but required settings are missing: %s", strings.Join(missing, ", "))
	}
	return nil
}

// RetentionConfig controls how long data is kept in each hypertable.
// Values are in days. Minimum 1 day to prevent accidental data loss.
type RetentionConfig struct {
	SrvlogDays          int // Default 90.
	NetlogDays          int // Default 90.
	AppLogDays          int // Default 90.
	NotificationLogDays int // Default 30.
	RsyslogStatsDays    int // Default 30.
	MetricsDays         int // Default 30.
}

// LogShipperConfig configures the built-in log shipper that sends taillight's
// own application logs to the applog ingest endpoint.
type LogShipperConfig struct {
	Enabled     bool          // Enable the log shipper.
	APIKey      string        // Bearer token for the ingest endpoint.
	Service     string        // Service name attached to every log entry.
	Component   string        // Optional component name.
	Host        string        // Override hostname (empty = os.Hostname()).
	MinLevel    slog.Level    // Minimum log level to ship (default: info).
	BatchSize   int           // Entries per HTTP request (0 = default 100).
	FlushPeriod time.Duration // Flush interval (0 = default 1s).
	BufferSize  int           // Buffered channel capacity (0 = default 1024).
}

// NetboxConfig configures the optional Netbox enrichment client used on the
// netlog detail page. When disabled, the enrichment endpoint is not registered
// and the frontend hides its panel. Logger is left for the caller to set.
type NetboxConfig struct {
	Enabled bool
	netbox.Config
}

// AnalysisConfig configures the LLM-based log analysis feature. Feed selection
// and scheduling now live in the analysis_schedules table — managed via the UI
// or API rather than configuration.
type AnalysisConfig struct {
	Enabled       bool          // Enable analysis.
	API           string        // Backend API: AnalysisAPIOllama (default) or AnalysisAPIOpenAI.
	OllamaURL     string        // Ollama API URL. Used when API is "ollama".
	APIURL        string        // Base URL of the OpenAI-compatible server, without /v1. Required when API is "openai".
	APIKey        string        // Bearer key for the OpenAI-compatible server. Required when API is "openai".
	CAFile        string        // PEM bundle trusted in addition to the system roots when API is "openai". Empty = system roots only.
	Model         string        // Model name.
	Temperature   float64       // Sampling temperature.
	NumCtx        int           // Context window size. Not sent when API is "openai": the server owns it.
	PromptsDir    string        // Optional directory holding system.md and user.md; empty = use embedded defaults.
	OllamaTimeout time.Duration // Per-request HTTP timeout for chat calls, on either API. Default 2h.
	RunTimeout    time.Duration // Wall-clock bound for a full analysis run (gather + prompt + chat + persist, including any validator retry). Default 4h. Should comfortably exceed OllamaTimeout to leave room for a structure-validation retry.
	// Report-completion email recipients are configured per schedule
	// (analysis_schedules.notify_emails), not here.
	AppLog AppLogAnalysisConfig // Caps for applog runs; see analysis.applog.* in config.yml.example.
}

// The values analysis.api takes.
const (
	AnalysisAPIOllama = "ollama"
	AnalysisAPIOpenAI = "openai"
)

// Validate returns an error when analysis is enabled with a backend that
// cannot work, so it fails at startup instead of at the first report.
func (c AnalysisConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	switch c.API {
	case AnalysisAPIOllama:
		return nil
	case AnalysisAPIOpenAI:
		missing := []string{}
		if c.APIURL == "" {
			missing = append(missing, "analysis.api_url")
		}
		if c.APIKey == "" {
			missing = append(missing, "analysis.api_key")
		}
		if len(missing) > 0 {
			return fmt.Errorf("analysis.api is %q but required settings are missing: %s", AnalysisAPIOpenAI, strings.Join(missing, ", "))
		}
		return nil
	default:
		return fmt.Errorf("analysis.api %q is not supported: use %q or %q", c.API, AnalysisAPIOllama, AnalysisAPIOpenAI)
	}
}

// AppLogAnalysisConfig bounds how much applog data an analysis run feeds the
// model. A zero field means "use the analyzer's default", which is sized for
// a 32k context window; set a field to raise it on hardware with more room.
// The field set mirrors analyzer.AppLogCaps exactly so the two convert
// directly.
type AppLogAnalysisConfig struct {
	RankedServices           int // Services covered in depth, in rank order.
	ErrorTemplatesPerService int // ERROR/FATAL templates per ranked service.
	WarnTemplatesPerService  int // WARN templates per ranked service.
	NewTemplates             int // Templates first seen in the window, across all services.
	TemplateSamples          int // Top templates that get a sample row, errors first.
	SampleAttrsBytes         int // Compacted attrs per sample.
	SampleMsgChars           int // Message text per sample.
	SilentServices           int // Silent services and new services listed, each.
	SilentMinEventsPerDay    int // Rows the baseline rate must predict in the window for silence to count (the per-day rate itself for a day-long run).
	LongTailServices         int // Services in the long-tail table after the ranked ones.
}

// Load reads configuration from config.yml with environment variable overrides.
// An optional configFile path can be provided to use a specific file instead of
// searching default locations. Returns an error if the config file exists but
// cannot be parsed.
func Load(configFile ...string) (Config, error) {
	v := viper.New()

	// Defaults.
	v.SetDefault("database_url", "postgres://taillight:changeme@localhost:15432/taillight")
	v.SetDefault("listen_addr", ":8080")
	v.SetDefault("log_level", "info")
	v.SetDefault("otlp_min_level", "info")
	v.SetDefault("db_max_conns", 30)
	v.SetDefault("db_min_conns", 2)
	v.SetDefault("db_read_max_conns", 20)
	v.SetDefault("cors_allowed_origins", []string{})
	v.SetDefault("auth_enabled", true)
	v.SetDefault("auth_read_endpoints", true)
	v.SetDefault("demo_mode", false)
	v.SetDefault("cookie_secure", false)
	v.SetDefault("real_ip_header", "")
	v.SetDefault("trusted_proxies", []string{})
	v.SetDefault("notification_buffer_size", 1024)
	v.SetDefault("notification_workers", 4)
	v.SetDefault("metrics_addr", "")
	v.SetDefault("juniper_ref_path", "reference/juniper")
	v.SetDefault("logshipper.enabled", false)
	v.SetDefault("logshipper.service", "taillight")
	v.SetDefault("logshipper.component", "server")
	v.SetDefault("logshipper.min_level", "info")
	v.SetDefault("analysis.enabled", false)
	v.SetDefault("analysis.api", AnalysisAPIOllama)
	v.SetDefault("analysis.ollama_url", "http://localhost:11434")
	v.SetDefault("analysis.api_url", "")
	v.SetDefault("analysis.api_key", "")
	v.SetDefault("analysis.ca_file", "")
	v.SetDefault("analysis.model", "gpt-oss:20b")
	v.SetDefault("analysis.temperature", 0.3)
	v.SetDefault("analysis.num_ctx", 32768)
	v.SetDefault("analysis.prompts_dir", "")
	v.SetDefault("analysis.ollama_timeout", "2h")
	v.SetDefault("analysis.run_timeout", "4h")
	// analysis.applog.* carries no defaults here: an unset cap reads as 0
	// and the analyzer substitutes its own default (analyzer.DefaultAppLogCaps),
	// so the numbers live in one place.
	v.SetDefault("retention.srvlog_days", 90)
	v.SetDefault("retention.netlog_days", 90)
	v.SetDefault("retention.applog_days", 90)
	v.SetDefault("retention.notification_log_days", 30)
	v.SetDefault("retention.rsyslog_stats_days", 30)
	v.SetDefault("retention.metrics_days", 30)
	v.SetDefault("smtp.host", "")
	v.SetDefault("smtp.port", 587)
	v.SetDefault("smtp.from", "taillight@localhost")
	v.SetDefault("smtp.tls", true)
	v.SetDefault("smtp.auth_type", "plain")
	v.SetDefault("ldap.enabled", false)
	v.SetDefault("ldap.url", "ldaps://ipa.example.com:636")
	v.SetDefault("ldap.starttls", false)
	v.SetDefault("ldap.tls_skip_verify", false)
	v.SetDefault("ldap.bind_dn", "")
	v.SetDefault("ldap.bind_password", "")
	v.SetDefault("ldap.ca_bundle", "")
	v.SetDefault("ldap.user_search_base", "cn=users,cn=accounts,dc=example,dc=com")
	v.SetDefault("ldap.user_filter", "(&(objectClass=person)(uid=%s))")
	v.SetDefault("ldap.group_role_map", map[string]string{})
	v.SetDefault("oidc.enabled", false)
	v.SetDefault("oidc.issuer_url", "")
	v.SetDefault("oidc.client_id", "")
	v.SetDefault("oidc.client_secret", "")
	v.SetDefault("oidc.redirect_url", "")
	v.SetDefault("oidc.scopes", []string{})
	v.SetDefault("oidc.username_claim", "preferred_username")
	v.SetDefault("oidc.email_claim", "email")
	v.SetDefault("oidc.groups_claim", "groups")
	v.SetDefault("oidc.allowed_domains", []string{})
	v.SetDefault("oidc.allowed_users", []string{})
	v.SetDefault("oidc.allowed_groups", []string{})
	v.SetDefault("oidc.admin_groups", []string{})
	v.SetDefault("oidc.email_verified_required", true)
	v.SetDefault("notification.enabled", false)
	v.SetDefault("notification.rule_refresh_interval", "30s")
	v.SetDefault("notification.dispatch_workers", 4)
	v.SetDefault("notification.dispatch_buffer", 1024)
	v.SetDefault("notification.default_silence", "5m")
	v.SetDefault("notification.default_silence_max", "15m")
	v.SetDefault("notification.default_coalesce", "0s")
	v.SetDefault("notification.send_timeout", "10s")
	v.SetDefault("netbox.enabled", false)
	v.SetDefault("netbox.url", "")
	v.SetDefault("netbox.auth_scheme", "token")
	v.SetDefault("netbox.timeout", "3s")
	v.SetDefault("netbox.cache_ttl", "10m")
	v.SetDefault("netbox.tls_skip_verify", false)

	// Config file.
	if len(configFile) > 0 && configFile[0] != "" {
		v.SetConfigFile(configFile[0])
	} else {
		v.SetConfigName("config")
		v.SetConfigType("yml")
		v.AddConfigPath(".")
		v.AddConfigPath("/etc/taillight")
		v.AddConfigPath("/")
	}

	if err := v.ReadInConfig(); err != nil {
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); !ok {
			return Config{}, fmt.Errorf("read config file: %w", err)
		}
		// Config file not found is OK — use defaults and env vars.
	}

	// Environment variable overrides. The replacer maps dotted config keys to
	// underscore env names (netbox.token -> NETBOX_TOKEN).
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	trustedProxies, trustedProxyHosts, err := parseTrustedProxies(v.GetStringSlice("trusted_proxies"))
	if err != nil {
		return Config{}, err
	}
	// A header set through the environment (the .env route compose uses, with
	// the API port published on all interfaces) must name the proxies allowed
	// to send it. Compose passes an unset .env value as empty, which viper
	// ignores, so a non-empty value is exactly a header viper read from the
	// environment. A header set only in the config file keeps loading without
	// trusted_proxies; serve warns about it.
	if os.Getenv("REAL_IP_HEADER") != "" && len(trustedProxies) == 0 && len(trustedProxyHosts) == 0 {
		return Config{}, errors.New("REAL_IP_HEADER is set but no trusted proxies are configured: set TRUSTED_PROXIES (or trusted_proxies in config.yml) to the addresses of the proxies that send the header")
	}

	// Booleans, numbers and durations are parsed strictly, and a bad value stops
	// startup: viper's getters would read it as false or 0 with no error. An
	// absent key without a default is the zero value, which its consumer
	// replaces with its own default.
	var parseErrs []error
	getBool := func(key string) bool {
		s := v.GetString(key)
		b, err := strconv.ParseBool(s)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Errorf("config %s: %q is not a boolean, use true or false", key, s))
		}
		return b
	}
	getInt32 := func(key string) int32 {
		if !v.IsSet(key) {
			return 0
		}
		s := v.GetString(key)
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Errorf("config %s: %q is not a whole number", key, s))
		}
		return int32(n)
	}
	getInt := func(key string) int { return int(getInt32(key)) }
	getDays := func(key string) int {
		n := getInt(key)
		if n < 1 {
			parseErrs = append(parseErrs, fmt.Errorf("config %s: must be at least 1 day, given as a plain number such as 90", key))
		}
		return n
	}
	getDuration := func(key string) time.Duration {
		if !v.IsSet(key) {
			return 0
		}
		s := v.GetString(key)
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			parseErrs = append(parseErrs, fmt.Errorf("config %s: %q is not a duration, use a number with a unit such as 30s, 10m or 2h", key, s))
		}
		return d
	}

	cfg := Config{
		DatabaseURL:            v.GetString("database_url"),
		ListenAddr:             v.GetString("listen_addr"),
		LogLevel:               parseLogLevel(v.GetString("log_level")),
		OTLPMinLevel:           parseLogLevel(v.GetString("otlp_min_level")),
		DBMaxConns:             getInt32("db_max_conns"),
		DBMinConns:             getInt32("db_min_conns"),
		DBReadMaxConns:         getInt32("db_read_max_conns"),
		CORSAllowedOrigins:     v.GetStringSlice("cors_allowed_origins"),
		AuthEnabled:            getBool("auth_enabled"),
		AuthReadEndpoints:      getBool("auth_read_endpoints"),
		DemoMode:               getBool("demo_mode"),
		CookieSecure:           getBool("cookie_secure"),
		RealIPHeader:           v.GetString("real_ip_header"),
		TrustedProxies:         trustedProxies,
		TrustedProxyHosts:      trustedProxyHosts,
		NotificationBufferSize: getInt("notification_buffer_size"),
		NotificationWorkers:    getInt("notification_workers"),
		MetricsAddr:            v.GetString("metrics_addr"),
		JuniperRefPath:         v.GetString("juniper_ref_path"),
		LogShipper: LogShipperConfig{
			Enabled:     getBool("logshipper.enabled"),
			APIKey:      v.GetString("logshipper.api_key"),
			Service:     v.GetString("logshipper.service"),
			Component:   v.GetString("logshipper.component"),
			Host:        v.GetString("logshipper.host"),
			MinLevel:    parseLogLevel(v.GetString("logshipper.min_level")),
			BatchSize:   getInt("logshipper.batch_size"),
			FlushPeriod: getDuration("logshipper.flush_period"),
			BufferSize:  getInt("logshipper.buffer_size"),
		},
		Analysis: AnalysisConfig{
			Enabled:       getBool("analysis.enabled"),
			API:           v.GetString("analysis.api"),
			OllamaURL:     v.GetString("analysis.ollama_url"),
			APIURL:        v.GetString("analysis.api_url"),
			APIKey:        v.GetString("analysis.api_key"),
			CAFile:        v.GetString("analysis.ca_file"),
			Model:         v.GetString("analysis.model"),
			Temperature:   v.GetFloat64("analysis.temperature"),
			NumCtx:        getInt("analysis.num_ctx"),
			PromptsDir:    v.GetString("analysis.prompts_dir"),
			OllamaTimeout: getDuration("analysis.ollama_timeout"),
			RunTimeout:    getDuration("analysis.run_timeout"),
			AppLog: AppLogAnalysisConfig{
				RankedServices:           getInt("analysis.applog.ranked_services"),
				ErrorTemplatesPerService: getInt("analysis.applog.error_templates_per_service"),
				WarnTemplatesPerService:  getInt("analysis.applog.warn_templates_per_service"),
				NewTemplates:             getInt("analysis.applog.new_templates"),
				TemplateSamples:          getInt("analysis.applog.template_samples"),
				SampleAttrsBytes:         getInt("analysis.applog.sample_attrs_bytes"),
				SampleMsgChars:           getInt("analysis.applog.sample_msg_chars"),
				SilentServices:           getInt("analysis.applog.silent_services"),
				SilentMinEventsPerDay:    getInt("analysis.applog.silent_min_events_per_day"),
				LongTailServices:         getInt("analysis.applog.long_tail_services"),
			},
		},
		Notification: notification.Config{
			Enabled:             getBool("notification.enabled"),
			RuleRefreshInterval: getDuration("notification.rule_refresh_interval"),
			DispatchWorkers:     getInt("notification.dispatch_workers"),
			DispatchBuffer:      getInt("notification.dispatch_buffer"),
			SendTimeout:         getDuration("notification.send_timeout"),
			DefaultSilence:      getDuration("notification.default_silence"),
			DefaultSilenceMax:   getDuration("notification.default_silence_max"),
			DefaultCoalesce:     getDuration("notification.default_coalesce"),
		},
		LDAP: LDAPConfig{
			Enabled: getBool("ldap.enabled"),
			Config: ldap.Config{
				URL:            v.GetString("ldap.url"),
				StartTLS:       getBool("ldap.starttls"),
				TLSSkipVerify:  getBool("ldap.tls_skip_verify"),
				CABundle:       v.GetString("ldap.ca_bundle"),
				BindDN:         v.GetString("ldap.bind_dn"),
				BindPassword:   v.GetString("ldap.bind_password"),
				UserSearchBase: v.GetString("ldap.user_search_base"),
				UserFilter:     v.GetString("ldap.user_filter"),
				GroupRoleMap:   v.GetStringMapString("ldap.group_role_map"),
			},
		},
		OIDC: OIDCConfig{
			Enabled: getBool("oidc.enabled"),
			Config: oidcauth.Config{
				IssuerURL:             v.GetString("oidc.issuer_url"),
				ClientID:              v.GetString("oidc.client_id"),
				ClientSecret:          v.GetString("oidc.client_secret"),
				RedirectURL:           v.GetString("oidc.redirect_url"),
				Scopes:                v.GetStringSlice("oidc.scopes"),
				UsernameClaim:         v.GetString("oidc.username_claim"),
				EmailClaim:            v.GetString("oidc.email_claim"),
				GroupsClaim:           v.GetString("oidc.groups_claim"),
				AllowedDomains:        v.GetStringSlice("oidc.allowed_domains"),
				AllowedUsers:          v.GetStringSlice("oidc.allowed_users"),
				AllowedGroups:         v.GetStringSlice("oidc.allowed_groups"),
				AdminGroups:           v.GetStringSlice("oidc.admin_groups"),
				EmailVerifiedRequired: getBool("oidc.email_verified_required"),
			},
		},
		SMTP: backend.EmailGlobalConfig{
			Host:     v.GetString("smtp.host"),
			Port:     getInt("smtp.port"),
			Username: v.GetString("smtp.username"),
			Password: v.GetString("smtp.password"),
			From:     v.GetString("smtp.from"),
			TLS:      getBool("smtp.tls"),
			AuthType: v.GetString("smtp.auth_type"),
		},
		Netbox: NetboxConfig{
			Enabled: getBool("netbox.enabled"),
			Config: netbox.Config{
				URL:           v.GetString("netbox.url"),
				Token:         v.GetString("netbox.token"),
				AuthScheme:    v.GetString("netbox.auth_scheme"),
				Timeout:       getDuration("netbox.timeout"),
				CacheTTL:      getDuration("netbox.cache_ttl"),
				TLSSkipVerify: getBool("netbox.tls_skip_verify"),
			},
		},
		Retention: RetentionConfig{
			SrvlogDays:          getDays("retention.srvlog_days"),
			NetlogDays:          getDays("retention.netlog_days"),
			AppLogDays:          getDays("retention.applog_days"),
			NotificationLogDays: getDays("retention.notification_log_days"),
			RsyslogStatsDays:    getDays("retention.rsyslog_stats_days"),
			MetricsDays:         getDays("retention.metrics_days"),
		},
	}
	if cfg.Notification.RuleRefreshInterval <= 0 || cfg.Notification.SendTimeout <= 0 {
		parseErrs = append(parseErrs, errors.New("config notification: rule_refresh_interval and send_timeout must be longer than 0"))
	}
	if err := errors.Join(parseErrs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// proxyHostName matches a host name whose last label has a letter, so that a
// mistyped address is an error and not a name.
var proxyHostName = regexp.MustCompile(`^([A-Za-z0-9_-]+\.)*[A-Za-z0-9_-]*[A-Za-z][A-Za-z0-9_-]*$`)

// parseTrustedProxies converts trusted_proxies entries (CIDRs, bare IPs or
// host names) into prefixes and names; a bare IP becomes a single-address
// prefix.
func parseTrustedProxies(entries []string) (prefixes []netip.Prefix, hosts []string, err error) {
	for _, entry := range entries {
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			if proxyHostName.MatchString(entry) {
				hosts = append(hosts, entry)
				continue
			}
			addr, addrErr := netip.ParseAddr(entry)
			if addrErr != nil {
				return nil, nil, fmt.Errorf("parse trusted_proxies entry %q: %w", entry, err)
			}
			p = netip.PrefixFrom(addr, addr.BitLen())
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, hosts, nil
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
