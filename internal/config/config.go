// Package config loads aurora.toml, applies defaults and validates the result.
//
// The lookup order is --config, then $HOME/aurora.toml, then ./config/aurora.toml.
// A file named with --config is the only one read; if it is missing the load
// fails rather than falling back, because a typo in a path must not silently
// run on defaults.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

var (
	ErrMissingAPIKey     = errors.New("AURORA_API_KEY environment variable is required in production")
	ErrInsecureAPIKey    = errors.New("insecure API key detected; please set a secure AURORA_API_KEY")
	ErrInvalidServerPort = errors.New("invalid server.port")
)

var insecureKeys = map[string]bool{
	"aurora-api-key-default": true,
	"changeme":               true,
	"secret":                 true,
	"api-key":                true,
	"":                       true,
}

const minProductionAPIKeyLength = 32

type Config struct {
	Server ServerConfig `mapstructure:"server"`
	Log    LogConfig    `mapstructure:"log"`
	DB     DBConfig     `mapstructure:"db"`
	API    APIConfig    `mapstructure:"api"`
}

type ServerConfig struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

type LogConfig struct {
	Level string `mapstructure:"level"`
	Path  string `mapstructure:"path"`
}

// DBConfig configures the SQLite database location. SQLite is the only
// backend: the old db.type knob (v1.9x) was set-but-never-read and has been
// removed so an operator can't expect a non-existent alternate backend.
type DBConfig struct {
	Path string `mapstructure:"path"`
}

type APIConfig struct {
	Key string `mapstructure:"key"`
}

// ValidateDurationValues rejects a duration key whose string value cannot be
// parsed. DurationSeconds falls back to its default for such a value, which is
// right for an absent or non-positive one but hides a typo like "1am" behind a
// timeout the operator did not choose. Non-positive spellings ("0s") keep the
// documented fallback.
func ValidateDurationValues() error {
	for _, key := range []string{"http.timeout", "http.rateLimit.window", "oracle.scheduler.checkInterval"} {
		value, ok := viper.Get(key).(string)
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		if _, err := time.ParseDuration(value); err == nil {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 0 {
			continue
		}
		return fmt.Errorf("invalid %s %q: use a duration like 30s or a number of seconds", key, value)
	}
	return nil
}

func Load() (*Config, error) {
	return load("")
}

// LoadFile reads exactly the given config file instead of the discovery order.
// An explicit path must exist and parse: the CLI's --config behaves the same
// way, so a typo cannot leave the server running on defaults it never asked
// for.
func LoadFile(path string) (*Config, error) {
	return load(path)
}

func load(explicitPath string) (*Config, error) {
	viper.SetDefault("server.host", "0.0.0.0")
	viper.SetDefault("server.port", 8080)
	viper.SetDefault("log.level", "info")
	viper.SetDefault("log.path", "./logs")
	viper.SetDefault("db.path", "./data/aurora.db")
	// REST API per-client rate limiting (v1.19). Disabled by default; operators
	// opt in so enabling it can never silently break existing traffic.
	viper.SetDefault("api.rateLimit.enabled", false)
	viper.SetDefault("api.rateLimit.requests", 120)
	viper.SetDefault("api.rateLimit.window", time.Minute)
	// Rate limiter trusts X-Forwarded-For / X-Real-IP / True-Client-IP ONLY
	// when the direct TCP peer is on this allow-list of proxies/CDNs
	// (v1.69). Defaults to empty: every client keys on its socket peer, so
	// spoofed forwarded headers can never rotate past the budget.
	viper.SetDefault("api.rateLimit.trustedProxies", []string{})
	// Cross-origin allow-list for browser API clients. Defaults to empty, so
	// no Access-Control-Allow-Origin header is emitted. Add only origins that
	// must read authenticated responses cross-origin; a broad list increases
	// which browser scripts can read those responses when they can supply the
	// API key (v1.64, TASK-077).
	viper.SetDefault("api.cors.allowedOrigins", []string{})
	// Oracle scheduler poll cadence (v1.21). The scheduler's own per-source
	// interval still gates when each feed is due; this is how often it checks.
	viper.SetDefault("oracle.scheduler.checkInterval", time.Second)
	// Default lottery winner count (v1.93, TASK-247): mirrors the CLI's
	// `lottery.defaultCount` (registered in cmd/aurora/cmd/root.go) so the REST
	// endpoint resolves an omitted winner_count to the SAME configured default
	// the CLI does — the API handler previously applied a hardcoded 3, so a
	// config `lottery.defaultCount = 4` drew 4 through the CLI but 3 via API.
	viper.SetDefault("lottery.defaultCount", 3)

	// Read the optional config file with the same lookup order the CLI uses
	// (AGENTS.md: 1. $HOME/aurora.toml  2. ./config/aurora.toml). Previously
	// Load() never called ReadInConfig, so the API binary silently ignored
	// every [server]/[log]/[db]/[api.rateLimit]/[api.cors]/[oracle.scheduler]
	// value operators placed in config/aurora.toml and ran on hardcoded
	// defaults with no error (ISS-087, TASK-094). A missing file is fine (env
	// + defaults); a present-but-unparseable file must fail loudly instead of
	// silently running on defaults. The explicitly bound environment variables
	// below still take precedence over the file.
	if explicitPath != "" {
		if err := ValidateExplicitConfigPath(explicitPath); err != nil {
			return nil, err
		}
		viper.SetConfigFile(explicitPath)
	} else {
		viper.SetConfigName("aurora")
		viper.SetConfigType("toml")
		viper.AddConfigPath("$HOME")
		viper.AddConfigPath("./config")
	}
	if err := loadConfigFileIfPresent(); err != nil {
		return nil, err
	}
	if err := ValidateDurationValues(); err != nil {
		return nil, err
	}

	// The environment surface is explicit and deliberately small: exactly the
	// three variables bound here. AURORA_API_KEY is the documented production
	// key mechanism (ErrMissingAPIKey names it, v1.73/ISS-079: Load() used to
	// read only the config file, so production always failed even when the
	// operator set it). The listen-address pair completes the help's
	// flag > env > config > default chain (TASK-273, ISS-269). AURORA_ENV is
	// read with os.Getenv in resolveAPIKey: it selects validation behavior,
	// not a config value.
	//
	// viper.AutomaticEnv() is intentionally NOT called. With no prefix it
	// matches the literal dotted key ("API.KEY", "HTTP.TIMEOUT"), which is not
	// the documented spelling, and Viper consults it before BindEnv, so a
	// stray dotted environment name would beat the explicit bindings below.
	// Pairing it with SetEnvPrefix("AURORA") + SetEnvKeyReplacer(".", "_")
	// would instead turn every key in this loader into an undocumented
	// AURORA_* variable. A larger surface must arrive as a reviewed change
	// with tests and docs, not by re-enabling AutomaticEnv.
	_ = viper.BindEnv("api.key", "AURORA_API_KEY")
	// The listen host/port had no env channel either: after the round-150 flag
	// surface work, `--host`/`--port` did not exist and config/aurora.toml was
	// the only way to escape a busy 0.0.0.0:8080. Bind the documented variables
	// so the flag > env > config > default precedence the help promises actually
	// holds for the listen address too (TASK-273, ISS-269).
	_ = viper.BindEnv("server.host", "AURORA_SERVER_HOST")
	_ = viper.BindEnv("server.port", "AURORA_SERVER_PORT")

	var cfg Config
	if err := viper.Unmarshal(&cfg); err != nil {
		return nil, err
	}
	if cfg.Server.Port < 1 || cfg.Server.Port > 65535 {
		return nil, fmt.Errorf("%w: %d must be between 1 and 65535", ErrInvalidServerPort, cfg.Server.Port)
	}

	resolvedKey, err := resolveAPIKey(cfg.API.Key)
	if err != nil {
		return nil, err
	}
	cfg.API.Key = resolvedKey
	// Mirror into viper so GetAPIKey() (used by api.NewServer) returns the same
	// key we just resolved — including the auto-generated dev key.
	viper.Set("api.key", resolvedKey)

	return &cfg, nil
}

func GetAPIKey() string {
	return viper.GetString("api.key")
}

// RateLimitEnabled reports whether per-client API rate limiting is enabled
// (v1.19). Defaults to off; enable via api.rateLimit.enabled=true.
func RateLimitEnabled() bool {
	return viper.GetBool("api.rateLimit.enabled")
}

// RateLimitRequests returns the per-client request budget (default 120).
func RateLimitRequests() int {
	return viper.GetInt("api.rateLimit.requests")
}

// DurationSeconds resolves a viper duration key, interpreting bare TOML
// numbers and numeric strings as SECONDS (the TASK-110 rule). fallback is
// returned when the key is absent, negative, or zero.
//
// A plain number in TOML (`foo = 60`) is unmarshaled by viper as an int, and
// viper.GetDuration/cast turns int64(60) into time.Duration(60) = 60
// NANOSECONDS — a 60ns HTTP timeout fails every request, a 10ns rate-limit
// window resets the budget on every request (limiter silently disabled), and
// a 250ns scheduler ticker busy-polls. Only a string like "1m" worked through
// the raw viper path. Numbers, numeric strings, "1m"-style strings and
// Duration values all resolve correctly here (TASK-110 fixed only the first
// key this was applied to; http.timeout, http.rateLimit.window and
// oracle.scheduler.checkInterval carry the same bug until routed through
// this helper — TASK-118, ISS-110).
func DurationSeconds(key string, fallback time.Duration) time.Duration {
	switch v := viper.Get(key).(type) {
	case string:
		// Positive only: a "0s"/"-5s" string used to be returned verbatim, and
		// net/http treats a non-positive Client.Timeout as "no timeout at all",
		// so the guard that rejects numeric zero and negatives let the string
		// spelling disable the limit entirely.
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	case int:
		if v > 0 {
			return time.Duration(v) * time.Second
		}
	case int64:
		if v > 0 {
			return time.Duration(v) * time.Second
		}
	case float64:
		if v > 0 {
			return time.Duration(v) * time.Second
		}
	case time.Duration:
		if v > 0 {
			return v
		}
	}
	return fallback
}

// RateLimitWindow returns the rate-limit window (default 1 minute). See
// DurationSeconds for why bare numbers must not reach viper.GetDuration.
func RateLimitWindow() time.Duration {
	return DurationSeconds("api.rateLimit.window", time.Minute)
}

// RateLimitTrustedProxies returns the CIDRs/single IPs whose forwarded
// client headers the rate limiter may believe (default: empty — no proxy is
// trusted, every client keys on its socket peer). See the middleware docs in
// internal/api/middleware/ratelimit.go for the trust model (v1.69).
func RateLimitTrustedProxies() []string {
	return viper.GetStringSlice("api.rateLimit.trustedProxies")
}

// OracleSchedulerCheckInterval returns how often the oracle fetch scheduler
// polls sources for due feeds (default 1s). Per-source Interval still controls
// when each feed is due. Routed through DurationSeconds so a bare TOML number
// (`checkInterval = 250`) means 250 SECONDS, not 250 nanoseconds — the latter
// would make the scheduler's ticker busy-poll (TASK-118, ISS-110).
func OracleSchedulerCheckInterval() time.Duration {
	return DurationSeconds("oracle.scheduler.checkInterval", time.Second)
}

// LotteryDefaultCount returns the winner count applied by the REST lottery
// create endpoint when a request omits winner_count (default 3). The CLI
// resolves its own `-c` absence to the same configured
// `lottery.defaultCount` (cmd/aurora/cmd/lottery.go); this getter lets the API
// handler apply the identical configured default instead of a hardcoded 3, so
// REST and CLI agree on a non-3 configured default (TASK-247, ISS-…).
func LotteryDefaultCount() int {
	return viper.GetInt("lottery.defaultCount")
}

// AllowedCORSOrigins returns the origins allowed to read API responses
// cross-origin (default: empty, so no CORS grant is emitted). Add only exact
// browser origins that need the API; a broad allow-list lets more scripts read
// authenticated responses when they can supply the key (v1.64, TASK-077).
func AllowedCORSOrigins() []string {
	return viper.GetStringSlice("api.cors.allowedOrigins")
}

// loadConfigFileIfPresent reads the optional TOML config file that Load()
// located via SetConfigName/AddConfigPath. A missing file is not an error
// (defaults and env stand alone); a file that exists but cannot be parsed is
// an error so an operator's config mistake surfaces at boot instead of
// silently running on defaults.
func loadConfigFileIfPresent() error {
	if err := viper.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if errors.As(err, &notFound) {
			return nil
		}
		return fmt.Errorf("failed to load config file %s: %w", viper.ConfigFileUsed(), err)
	}
	return nil
}

// ValidateExplicitConfigPath rejects the two paths Viper cannot describe: a
// directory, and a file without an extension (it answers both with "Unsupported
// Config Type \"\"" before reading anything). A missing file keeps Viper's own
// "open …: no such file or directory", which already names the path.
func ValidateExplicitConfigPath(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return fmt.Errorf("config path %s is a directory", path)
	}
	if filepath.Ext(path) == "" {
		return fmt.Errorf("config file %s has no extension; Aurora reads .toml", path)
	}
	return nil
}

func GenerateAPIKey() (string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", fmt.Errorf("generate API key: %w", err)
	}
	return base64.URLEncoding.EncodeToString(key), nil
}

// resolveAPIKey validates the supplied key (or generates a dev one when missing)
// and returns the effective key to use.
//
// In production, an empty or known-insecure key is rejected with an error.
// In any other environment, an empty key triggers generation of a random 32-byte
// key (printed once to stdout) so local development just works.
func resolveAPIKey(key string) (string, error) {
	isProduction := strings.ToLower(os.Getenv("AURORA_ENV")) == "production"

	if isProduction {
		if key == "" {
			return "", ErrMissingAPIKey
		}
		if len(key) < minProductionAPIKeyLength {
			return "", fmt.Errorf("%w: must be at least %d characters", ErrInsecureAPIKey, minProductionAPIKeyLength)
		}
		for i := 0; i < len(key); i++ {
			if key[i] < '!' || key[i] > '~' {
				return "", fmt.Errorf("%w: must contain only visible ASCII characters without spaces", ErrInsecureAPIKey)
			}
		}
		if insecureKeys[key] {
			return "", ErrInsecureAPIKey
		}
		return key, nil
	}

	if key != "" {
		return key, nil
	}

	generated, err := GenerateAPIKey()
	if err != nil {
		return "", fmt.Errorf("generate development API key: %w", err)
	}
	fmt.Printf("Generated development API key: %s\n", generated)
	return generated, nil
}

// knownSections are the top-level tables the loader reads. Anything else in the
// file is a key nothing looks at: viper ignores unknown keys by design, so a
// misspelled section — [database] for [db] — left the operator's setting on disk
// and silently unused, with the default in effect instead.
var knownSections = []string{"server", "log", "db", "api", "migrate", "lottery", "oracle", "http", "i18n"}

// UnknownSections reports the top-level tables in the loaded config file that no
// code reads, sorted. It is a report rather than an error because a newer
// version's key must not stop an older binary from starting.
func UnknownSections() []string {
	known := make(map[string]bool, len(knownSections))
	for _, name := range knownSections {
		known[name] = true
	}
	seen := map[string]bool{}
	for _, key := range viper.AllKeys() {
		if at := strings.IndexByte(key, '.'); at > 0 {
			key = key[:at]
		}
		if key == "" || known[key] {
			continue
		}
		seen[key] = true
	}
	unknown := make([]string, 0, len(seen))
	for name := range seen {
		unknown = append(unknown, name)
	}
	sort.Strings(unknown)
	return unknown
}
