package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain isolates $HOME so Load()'s config-file lookup (added in TASK-094:
// $HOME/aurora.toml then ./config/aurora.toml) never picks up a developer's
// real ~/aurora.toml — the defaults tests must run against a clean baseline.
//
// The isolation dir is a NEW unique subdirectory (os.MkdirTemp), not the
// shared os.TempDir() itself: viper's SetConfigName("aurora") search matches a
// bare `aurora` file in $HOME too, and in a shared /tmp any other process's
// binary/data named `aurora` (a test run, a parallel agent checkout) would be
// mistaken for the config file and fail to parse as TOML (found round-147 when
// /tmp/aurora existed and every config test failed with "invalid character at
// start of key"). The dir is removed afterward so the /tmp fixture leaks
// nothing.
func TestMain(m *testing.M) {
	if os.Getenv("AURORA_TEST_KEEP_HOME") == "" {
		if dir, err := os.MkdirTemp("", "aurora-config-test-"); err == nil {
			_ = os.Setenv("HOME", dir)
			defer os.RemoveAll(dir)
		} else {
			// Fall back to the shared temp dir rather than failing the suite.
			_ = os.Setenv("HOME", os.TempDir())
		}
	}
	os.Exit(m.Run())
}

// resetViper clears viper state so each test starts from a known baseline.
func resetViper() {
	viper.Reset()
}

// captureStdout captures stdout for the duration of fn.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w

	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()

	fn()
	require.NoError(t, w.Close())
	os.Stdout = orig
	return <-done
}

// setDevEnv forces AURORA_ENV=development in a way that does not leak across tests.
func setDevEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AURORA_ENV", "development")
}

func TestLoad_Defaults(t *testing.T) {
	resetViper()
	setDevEnv(t)

	cfg, err := Load()
	require.NoError(t, err)
	require.NotNil(t, cfg)

	assert.Equal(t, "0.0.0.0", cfg.Server.Host)
	assert.Equal(t, 8080, cfg.Server.Port)
	assert.Equal(t, "info", cfg.Log.Level)
	assert.Equal(t, "./logs", cfg.Log.Path)
	assert.Equal(t, "./data/aurora.db", cfg.DB.Path)
	assert.NotEmpty(t, cfg.API.Key, "dev mode should auto-generate an API key")
}

// TestLoad_ReadsConfigFile is the ISS-087/TASK-094 regression: cmd/api's only
// config path (Load) never called ReadInConfig, so config/aurora.toml values
// were silently ignored by the API binary. Load must now honor a TOML file
// found via the documented lookup order. The test drives $HOME -> temp dir
// (exactly the production mechanism: $HOME/aurora.toml) because go test's cwd
// is the package dir, so the repo's ./config/aurora.toml is never in scope.
// Note: api.key is deliberately absent from the fixture — the API key is an
// env-only mechanism (AURORA_API_KEY, v1.73), so a config-file key is NOT a
// source and must not be asserted either way.
func TestLoad_ReadsConfigFile(t *testing.T) {
	resetViper()
	setDevEnv(t)

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "aurora.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`
[server]
host = "127.0.0.1"
port = 9099

[log]
level = "debug"
path = "/tmp/aurora-logs"

[db]
type = "sqlite"
path = "/tmp/aurora-data/aurora.db"
`), 0o644))
	t.Setenv("HOME", tmp)

	cfg, err := Load()
	require.NoError(t, err)
	require.NotNil(t, cfg)

	assert.Equal(t, "127.0.0.1", cfg.Server.Host, "server.host from config file must be honored")
	assert.Equal(t, 9099, cfg.Server.Port, "server.port from config file must be honored")
	assert.Equal(t, "debug", cfg.Log.Level)
	assert.Equal(t, "/tmp/aurora-logs", cfg.Log.Path, "log.path value from config file must be honored")
	assert.Equal(t, "/tmp/aurora-data/aurora.db", cfg.DB.Path,
		"db.path from config file must be honored (previously only the CLI read it)")
}

// TestLoadFile_UsesTheExplicitPath: aurora-api's --config must override the
// discovery order, exactly like the CLI's flag, so a container or systemd unit
// can point at its own file instead of copying it into ./config.
func TestLoadFile_UsesTheExplicitPath(t *testing.T) {
	resetViper()
	setDevEnv(t)

	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "aurora.toml"),
		[]byte("[server]\nport = 9099\n"), 0o644))
	t.Setenv("HOME", home)

	explicit := filepath.Join(t.TempDir(), "server.toml")
	require.NoError(t, os.WriteFile(explicit,
		[]byte("[server]\nhost = \"127.0.0.1\"\nport = 7077\n"), 0o644))

	cfg, err := LoadFile(explicit)
	require.NoError(t, err)
	assert.Equal(t, 7077, cfg.Server.Port, "the explicit file must win over $HOME/aurora.toml")
	assert.Equal(t, "127.0.0.1", cfg.Server.Host)
}

// TestLoadFile_MissingExplicitPathFails: a misspelled --config must not fall
// back to discovery or defaults, which would start the server on a config the
// operator never chose.
func TestLoadFile_MissingExplicitPathFails(t *testing.T) {
	resetViper()
	setDevEnv(t)

	_, err := LoadFile(filepath.Join(t.TempDir(), "nope.toml"))
	require.Error(t, err)
}

// TestLoad_MalformedConfigFileFails loudly: a file that exists but cannot be
// parsed must not silently fall back to defaults (that is exactly the silent
// misconfiguration class ISS-087 forbids).
func TestLoad_MalformedConfigFileFails(t *testing.T) {
	resetViper()
	setDevEnv(t)

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "aurora.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[unclosed\nkey = = value"), 0o644))
	t.Setenv("HOME", tmp)

	_, err := Load()
	require.Error(t, err, "unparseable config file must fail Load, not run on defaults")
	assert.Contains(t, err.Error(), "aurora.toml", "error should name the offending config file")
}

// TestLoad_EnvKeyStillWinsWithConfigFilePresent guards the precedence after the
// config-file read: AURORA_API_KEY (the documented, env-only key mechanism)
// must still resolve even when a $HOME/aurora.toml exists and introduces other
// settings into the same viper instance.
func TestLoad_EnvKeyStillWinsWithConfigFilePresent(t *testing.T) {
	resetViper()
	setDevEnv(t)

	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "aurora.toml"), []byte(`
[server]
port = 9123
`), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("AURORA_API_KEY", "live_secure_random_value_xyz_123")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, "live_secure_random_value_xyz_123", cfg.API.Key,
		"AURORA_API_KEY env must be honored alongside a config file")
	require.Equal(t, 9123, cfg.Server.Port, "config file and env should coexist")
}

// TestLoad_EnvOverridesServerHostPort pins the AURORA_SERVER_HOST /
// AURORA_SERVER_PORT env channel (TASK-273, ISS-269). Before it, the help
// text's "environment variables, configuration file and defaults" precedence
// was only true for the API key — operators colliding on the busy default
// 0.0.0.0:8080 had to edit a config file. Env must resolve straight into the
// loaded config.
func TestLoad_EnvOverridesServerHostPort(t *testing.T) {
	resetViper()
	setDevEnv(t)

	t.Setenv("AURORA_SERVER_HOST", "127.0.0.1")
	t.Setenv("AURORA_SERVER_PORT", "9081")

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", cfg.Server.Host, "AURORA_SERVER_HOST must override the default host")
	assert.Equal(t, 9081, cfg.Server.Port, "AURORA_SERVER_PORT must override the default port")
}

// TestLoad_EnvHostPortWinsWithConfigFilePresent checks env still beats a
// $HOME/aurora.toml that sets host/port, mirroring the API-key precedence
// test above: the documented chain is flag > env > config > default, so a
// portable deployment override (env) must not lose to a machine-specific
// config file.
func TestLoad_EnvHostPortWinsWithConfigFilePresent(t *testing.T) {
	resetViper()
	setDevEnv(t)

	tmp := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "aurora.toml"), []byte(`
[server]
host = "10.0.0.5"
port = 9123
`), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("AURORA_SERVER_HOST", "127.0.0.1")
	t.Setenv("AURORA_SERVER_PORT", "9081")

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", cfg.Server.Host, "env host must beat the config file")
	assert.Equal(t, 9081, cfg.Server.Port, "env port must beat the config file")
}

// TestLoad_EnvSurfaceIsExplicit pins the phase-16 decision: the loader's
// environment surface is exactly the three explicitly bound variables.
//
// The dotted names are what a bare viper.AutomaticEnv() matches -- Viper
// upper-cases the key without replacing "." -- and Viper consults that lookup
// before the explicit bindings, the config file and the defaults, so "LOG.LEVEL"
// used to beat the default "info". The AURORA_ prefix spellings are what a
// deliberate SetEnvPrefix/SetEnvKeyReplacer change would add for every key.
// Neither may reach the loaded config; the documented variables are covered
// above.
func TestLoad_EnvSurfaceIsExplicit(t *testing.T) {
	resetViper()
	setDevEnv(t)
	t.Cleanup(viper.Reset)

	t.Setenv("LOG.LEVEL", "debug")
	t.Setenv("API.RATELIMIT.REQUESTS", "999")
	t.Setenv("AURORA_LOG_LEVEL", "debug")
	t.Setenv("AURORA_DB_PATH", filepath.Join(t.TempDir(), "other.db"))

	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, "info", cfg.Log.Level, "LOG.LEVEL is not a documented environment spelling")
	assert.Equal(t, "./data/aurora.db", cfg.DB.Path, "AURORA_DB_PATH is not a supported variable")
	assert.Equal(t, 120, RateLimitRequests(),
		"the dotted environment spelling must not override the default")
}

// TestLoad_RejectsInvalidServerPort keeps a bad environment or config value
// from reaching resolveAddr. Port zero previously produced an ephemeral bind,
// and values above 65535 failed only after the database, scheduler and outbox
// had already started.
func TestLoad_RejectsInvalidServerPort(t *testing.T) {
	cases := []struct {
		name string
		port int
	}{
		{name: "zero", port: 0},
		{name: "negative", port: -1},
		{name: "above range", port: 65536},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetViper()
			t.Cleanup(viper.Reset)
			setDevEnv(t)
			viper.Set("server.port", tc.port)

			_, err := Load()
			require.ErrorIs(t, err, ErrInvalidServerPort)
		})
	}
}

func TestLoad_OverridesViaViperSet(t *testing.T) {
	resetViper()
	setDevEnv(t)

	viper.Set("server.host", "127.0.0.1")
	viper.Set("server.port", 9090)
	viper.Set("log.level", "debug")
	viper.Set("log.path", "/var/log/aurora")
	viper.Set("db.path", "/var/lib/aurora/db")
	viper.Set("api.key", "custom-dev-key")

	cfg, err := Load()
	require.NoError(t, err)
	require.NotNil(t, cfg)

	assert.Equal(t, "127.0.0.1", cfg.Server.Host)
	assert.Equal(t, 9090, cfg.Server.Port)
	assert.Equal(t, "debug", cfg.Log.Level)
	assert.Equal(t, "/var/log/aurora", cfg.Log.Path)
	assert.Equal(t, "/var/lib/aurora/db", cfg.DB.Path)
	assert.Equal(t, "custom-dev-key", cfg.API.Key)
}

func TestLoad_GeneratesDevKeyWhenMissing(t *testing.T) {
	resetViper()
	setDevEnv(t)

	cfg, err := Load()
	require.NoError(t, err)
	require.NotNil(t, cfg)

	// Confirm the generated key is a valid base64-url encoded 32-byte value.
	decoded, derr := base64.URLEncoding.DecodeString(cfg.API.Key)
	require.NoError(t, derr)
	assert.Len(t, decoded, 32)
}

func TestLoad_DevEmptyKeyPrintsGeneratedKey(t *testing.T) {
	resetViper()
	setDevEnv(t)
	// viper default for api.key is "" → Load() should auto-generate and print.

	out := captureStdout(t, func() {
		cfg, err := Load()
		require.NoError(t, err)
		assert.NotEmpty(t, cfg.API.Key)
	})
	assert.Contains(t, out, "Generated development API key:")
}

func TestLoad_ProductionRequiresKey(t *testing.T) {
	resetViper()
	t.Setenv("AURORA_ENV", "production")
	// No api.key set.

	cfg, err := Load()
	assert.Error(t, err)
	assert.Nil(t, cfg)
	assert.True(t,
		errors.Is(err, ErrMissingAPIKey) || strings.Contains(err.Error(), "AURORA_API_KEY"),
		"expected missing-key error, got: %v", err)
}

func TestLoad_ProductionRejectsInsecureKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"default", "aurora-api-key-default"},
		{"changeme", "changeme"},
		{"secret", "secret"},
		{"api-key", "api-key"},
		{"too-short", strings.Repeat("x", 31)},
		{"trailing-newline", strings.Repeat("x", 31) + "\n"},
		{"non-ascii", strings.Repeat("x", 31) + "é"},
		{"empty", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetViper()
			t.Setenv("AURORA_ENV", "production")
			viper.Set("api.key", tc.key)

			cfg, err := Load()
			assert.Error(t, err, "key=%q should be rejected", tc.key)
			assert.Nil(t, cfg)
			// Empty key triggers ErrMissingAPIKey (which is checked first in production);
			// all other insecure keys trigger ErrInsecureAPIKey.
			if tc.key == "" {
				assert.True(t, errors.Is(err, ErrMissingAPIKey),
					"key=%q expected ErrMissingAPIKey, got: %v", tc.key, err)
			} else {
				assert.True(t, errors.Is(err, ErrInsecureAPIKey),
					"key=%q expected ErrInsecureAPIKey, got: %v", tc.key, err)
			}
		})
	}
}

// TestLoad_APIKey_BindsAURORA_APIKeyEnv is the ISS-079 regression: Load() is
// the API server's only config path (cmd/api is its sole caller) and never
// read the documented AURORA_API_KEY variable, so production always failed
// with ErrMissingAPIKey even when the operator had set it (the CLI's
// AutomaticEnv in root.go does not help cmd/api). It must now resolve from
// the env var in both modes, and in dev mode must not silently mint a fresh
// random key instead of honoring the configured environment.
func TestLoad_APIKey_BindsAURORA_APIKeyEnv(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		resetViper()
		t.Setenv("AURORA_ENV", "production")
		t.Setenv("AURORA_API_KEY", "live_secure_random_value_xyz_123")
		cfg, err := Load()
		require.NoError(t, err, "production must start when AURORA_API_KEY is set")
		require.Equal(t, "live_secure_random_value_xyz_123", cfg.API.Key)
	})

	t.Run("development", func(t *testing.T) {
		resetViper()
		setDevEnv(t)
		t.Setenv("AURORA_API_KEY", "dev-fixed-key")
		cfg, err := Load()
		require.NoError(t, err)
		require.Equal(t, "dev-fixed-key", cfg.API.Key, "a set env key must be honored, not regenerated per boot")

		resetViper()
		setDevEnv(t)
		out := captureStdout(t, func() {
			cfg, err := Load()
			require.NoError(t, err)
			require.NotEmpty(t, cfg.API.Key)
		})
		require.NotContains(t, out, "Generated development API key:",
			"with AURORA_API_KEY set, no fresh key must be printed")
	})
}

func TestLoad_ProductionAcceptsSecureKey(t *testing.T) {
	resetViper()
	t.Setenv("AURORA_ENV", "production")
	viper.Set("api.key", "live_secure_random_value_xyz_123")

	cfg, err := Load()
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, "live_secure_random_value_xyz_123", cfg.API.Key)
}

func TestLoad_ProductionEnvironmentCaseInsensitive(t *testing.T) {
	resetViper()
	t.Setenv("AURORA_ENV", "PRODUCTION")
	// Empty key should still fail in production.
	cfg, err := Load()
	assert.Error(t, err)
	assert.Nil(t, cfg)
}

func TestGetAPIKey(t *testing.T) {
	resetViper()
	setDevEnv(t)
	viper.Set("api.key", "my-key")

	_, err := Load()
	require.NoError(t, err)

	assert.Equal(t, "my-key", GetAPIKey())
}

func TestGenerateAPIKey_ProducesValidBase64(t *testing.T) {
	key, err := GenerateAPIKey()
	require.NoError(t, err)
	require.NotEmpty(t, key)

	decoded, derr := base64.URLEncoding.DecodeString(key)
	require.NoError(t, derr)
	assert.Len(t, decoded, 32, "generated key should decode to 32 bytes")
}

func TestGenerateAPIKey_Uniqueness(t *testing.T) {
	// Generate several keys; collisions are astronomically unlikely.
	seen := make(map[string]struct{}, 100)
	for range 100 {
		k, err := GenerateAPIKey()
		require.NoError(t, err)
		_, dup := seen[k]
		assert.False(t, dup, "duplicate key generated: %s", k)
		seen[k] = struct{}{}
	}
}

func TestOracleSchedulerCheckInterval_DefaultAndOverride(t *testing.T) {
	resetViper()
	Load() // sets defaults (rate limit, scheduler interval)
	require.Equal(t, time.Second, OracleSchedulerCheckInterval(), "default scheduler check interval should be 1s")

	resetViper()
	viper.Set("oracle.scheduler.checkInterval", 5*time.Second)
	require.Equal(t, 5*time.Second, OracleSchedulerCheckInterval())
}

func TestRateLimitTrustedProxies_DefaultEmptyAndOverride(t *testing.T) {
	resetViper()
	Load()
	// Fail-safe default: no proxy is trusted by default, so the rate limiter
	// keys every client on its true socket peer (ISS-073).
	require.Empty(t, RateLimitTrustedProxies(), "default trusted-proxy list should be empty")

	resetViper()
	viper.Set("api.rateLimit.trustedProxies", []string{"203.0.113.10", "10.0.0.0/8"})
	require.Equal(t, []string{"203.0.113.10", "10.0.0.0/8"}, RateLimitTrustedProxies())
}

// TestRateLimitWindow_NumericSeconds is the regression test for the silent
// rate-limit disable (TASK-110): viper.GetDuration(cast.ToDuration) turns a
// bare integer TOML value like `window = 60` into time.Duration(60) = 60
// NANOSECONDS, so the fixed-window limiter reset its budget on every request
// whenever an operator configured the window as a plain number. Numbers and
// numeric strings are now interpreted as SECONDS.
func TestRateLimitWindow_NumericSeconds(t *testing.T) {
	resetViper()
	setDevEnv(t)
	_, err := Load()
	require.NoError(t, err)

	assert.Equal(t, time.Minute, RateLimitWindow(), "default remains 1 minute")

	// Bare integer (the TOML `window = 60` case) → 60 seconds, not 60ns.
	viper.Set("api.rateLimit.window", 60)
	assert.Equal(t, 60*time.Second, RateLimitWindow())

	// Float integer → seconds.
	viper.Set("api.rateLimit.window", float64(30))
	assert.Equal(t, 30*time.Second, RateLimitWindow())

	// Duration string passes through.
	viper.Set("api.rateLimit.window", "500ms")
	assert.Equal(t, 500*time.Millisecond, RateLimitWindow())

	// Numeric string treated as seconds (also previously broken → 0).
	viper.Set("api.rateLimit.window", "120")
	assert.Equal(t, 120*time.Second, RateLimitWindow())
}

// TestDurationSeconds_BareNumbersAsSeconds is the regression test for the v1.82
// hand-off note (TASK-118, ISS-110): TASK-110 fixed api.rateLimit.window, but
// http.timeout, http.rateLimit.window and oracle.scheduler.checkInterval were
// still read with raw viper.GetDuration, so a bare TOML number like
// `timeout = 60` resolved to 60 NANOSECONDS — a 60ns HTTP client timeout that
// fails every oracle fetch, a 10ns rate-limit window that resets the budget on
// every request (limiter silently disabled), and a 250ns scheduler ticker that
// busy-polls. DurationSeconds bakes the TASK-110 seconds rule into one helper
// all four keys go through.
func TestDurationSeconds_BareNumbersAsSeconds(t *testing.T) {
	resetViper()
	setDevEnv(t)
	_, err := Load()
	require.NoError(t, err)

	// Bare integers (the TOML `timeout = 60` case) → seconds, not nanoseconds.
	viper.Set("http.timeout", 60)
	assert.Equal(t, 60*time.Second, DurationSeconds("http.timeout", 10*time.Second), "http.timeout bare number → seconds")

	viper.Set("http.rateLimit.window", 10)
	assert.Equal(t, 10*time.Second, DurationSeconds("http.rateLimit.window", time.Minute), "http.rateLimit.window bare number → seconds")

	viper.Set("oracle.scheduler.checkInterval", 250)
	assert.Equal(t, 250*time.Second, DurationSeconds("oracle.scheduler.checkInterval", time.Second), "oracle.scheduler.checkInterval bare number → seconds")

	// Duration string passes through.
	viper.Set("http.timeout", "500ms")
	assert.Equal(t, 500*time.Millisecond, DurationSeconds("http.timeout", 10*time.Second))

	// Numeric string treated as seconds.
	viper.Set("http.timeout", "30")
	assert.Equal(t, 30*time.Second, DurationSeconds("http.timeout", 10*time.Second))

	// Negative / zero / absent → fallback (a 0 or negative window/timeout is
	// never a legitimate config, so the default must win rather than a 0ns tap).
	viper.Set("http.timeout", 0)
	assert.Equal(t, 10*time.Second, DurationSeconds("http.timeout", 10*time.Second), "zero falls back to default")
	viper.Set("http.rateLimit.window", -5)
	assert.Equal(t, time.Minute, DurationSeconds("http.rateLimit.window", time.Minute), "negative falls back to default")
	viper.Set("http.timeout", "not-a-duration")
	assert.Equal(t, 10*time.Second, DurationSeconds("http.timeout", 10*time.Second), "garbage falls back to default")

	// String zero/negative used to bypass the guard: the int branch rejected
	// them, but a "0s"/"-5s" string was returned verbatim, and net/http treats
	// a non-positive Client.Timeout as "no timeout at all" — the exact failure
	// the fallback exists to prevent.
	viper.Set("http.timeout", "0s")
	assert.Equal(t, 10*time.Second, DurationSeconds("http.timeout", 10*time.Second), "0s string falls back to default")
	viper.Set("http.timeout", "-5s")
	assert.Equal(t, 10*time.Second, DurationSeconds("http.timeout", 10*time.Second), "-5s string falls back to default")
	viper.Set("http.timeout", "0")
	assert.Equal(t, 10*time.Second, DurationSeconds("http.timeout", 10*time.Second), "0 string falls back to default")
}

// TestOracleSchedulerCheckInterval_BareNumbersAsSeconds pins the scheduler-key
// variant of the same bug: `checkInterval = 250` must mean 250 seconds, not
// 250 nanoseconds of ticker busy-polling (TASK-118, ISS-110).
func TestOracleSchedulerCheckInterval_BareNumbersAsSeconds(t *testing.T) {
	resetViper()
	setDevEnv(t)
	_, err := Load()
	require.NoError(t, err)

	viper.Set("oracle.scheduler.checkInterval", 250)
	assert.Equal(t, 250*time.Second, OracleSchedulerCheckInterval())

	viper.Set("oracle.scheduler.checkInterval", "1m")
	assert.Equal(t, time.Minute, OracleSchedulerCheckInterval())
}

// TestValidateDurationValues keeps a typo in a duration key from being hidden
// behind the fallback DurationSeconds applies for unparsable values.
func TestValidateDurationValues(t *testing.T) {
	accepted := []any{"30s", "1m", "10", 60, int64(5), 2.5, time.Minute}
	for _, v := range accepted {
		resetViper()
		viper.Set("http.timeout", v)
		require.NoErrorf(t, ValidateDurationValues(), "%v must be accepted", v)
	}

	for _, v := range []any{"1am", "10 minutes", "0.5"} {
		resetViper()
		viper.Set("http.timeout", v)
		err := ValidateDurationValues()
		require.Errorf(t, err, "%v must be rejected", v)
		assert.Contains(t, err.Error(), "http.timeout")
	}

	// A non-positive spelling keeps the documented fallback instead of failing.
	for _, v := range []any{"0s", "-5s"} {
		resetViper()
		viper.Set("http.timeout", v)
		require.NoErrorf(t, ValidateDurationValues(), "%v falls back by design", v)
	}
	resetViper()
}

// TestLoad_RejectsInvalidDuration: Load must fail during startup rather than run
// the server on a default the operator did not choose.
func TestLoad_RejectsInvalidDuration(t *testing.T) {
	resetViper()
	setDevEnv(t)

	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "aurora.toml"),
		[]byte("[http]\ntimeout = \"1am\"\n"), 0o644))
	t.Setenv("HOME", home)

	_, err := Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "http.timeout")
}

// TestLoadFile_RejectsPathsViperCannotDescribe: a directory or an extension-less
// path used to fail inside Viper as `Unsupported Config Type ""`, which names
// neither the path nor the reason.
func TestLoadFile_RejectsPathsViperCannotDescribe(t *testing.T) {
	resetViper()
	setDevEnv(t)

	_, err := LoadFile(t.TempDir())
	require.Error(t, err)
	require.Contains(t, err.Error(), "is a directory")

	_, err = LoadFile(filepath.Join(t.TempDir(), "aurora"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "has no extension")
}

// TestDurationSeconds_CoversEveryStoredType covers the three type branches the
// bare-integer test above never reaches. viper's stored type depends on how the
// value was written — a TOML float arrives as float64, an explicit
// time.Duration stays one, and a large integer can arrive as int64 — so a
// branch that stopped converting would turn `checkInterval = 250.0` into a
// 250-NANOSECOND ticker while the integer test still passed.
func TestDurationSeconds_CoversEveryStoredType(t *testing.T) {
	resetViper()

	// float64: a TOML float, e.g. `timeout = 60.0`.
	viper.Set("probe.float", 60.0)
	assert.Equal(t, 60*time.Second, DurationSeconds("probe.float", time.Second),
		"a float value is a number of seconds, not nanoseconds")

	// int64: a value viper stored as a 64-bit integer.
	viper.Set("probe.int64", int64(90))
	assert.Equal(t, 90*time.Second, DurationSeconds("probe.int64", time.Second),
		"an int64 value is a number of seconds")

	// time.Duration: some callers (and tests) set the value already typed.
	viper.Set("probe.duration", 45*time.Second)
	assert.Equal(t, 45*time.Second, DurationSeconds("probe.duration", time.Second),
		"an already-typed duration passes through unchanged")

	// Each branch keeps the positive-only rule: a non-positive value of any
	// stored type falls back, because a zero window/timeout disables the limit
	// it was meant to set.
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"probe.neg.float", -1.5},
		{"probe.zero.float", 0.0},
		{"probe.neg.int64", int64(-9)},
		{"probe.zero.int64", int64(0)},
		{"probe.neg.duration", -3 * time.Second},
		{"probe.zero.duration", time.Duration(0)},
	} {
		viper.Set(tc.key, tc.value)
		assert.Equalf(t, 7*time.Second, DurationSeconds(tc.key, 7*time.Second),
			"%s = %v is not a usable duration; the default must win", tc.key, tc.value)
	}
}

// TestUnknownSectionsNamesTablesNothingReads covers a mistake that used to be
// silent. viper ignores keys no code reads by design, so `[database]` written
// for `[db]` looked applied while the default path stayed in effect — the file
// said one thing and the process did another, with nothing in between to say so.
func TestUnknownSectionsNamesTablesNothingReads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aurora.toml")
	require.NoError(t, os.WriteFile(path, []byte(`
[db]
path = "x.db"

[database]
path = "y.db"

[i18n]
locale = "zh"
`), 0o600))

	resetViper()
	viper.SetConfigFile(path)
	require.NoError(t, viper.ReadInConfig())
	t.Cleanup(resetViper)

	require.Equal(t, []string{"database"}, UnknownSections(),
		"only the section nothing reads is reported, once")

	// A file of known sections reports none, so a correct config stays quiet.
	resetViper()
	clean := filepath.Join(dir, "clean.toml")
	require.NoError(t, os.WriteFile(clean, []byte("[db]\npath = \"x.db\"\n[i18n]\nlocale = \"zh\"\n"), 0o600))
	viper.SetConfigFile(clean)
	require.NoError(t, viper.ReadInConfig())
	require.Empty(t, UnknownSections())
}
