package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"pgregory.net/rapid"
)

// generatedConfigWord draws a TOML-safe lower-case word used for hostnames,
// log levels and file names.
func generatedConfigWord(t *rapid.T, label string, minLen, maxLen int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789-."
	return rapid.StringOfN(rapid.RuneFrom([]rune(alphabet)), minLen, maxLen, -1).Draw(t, label)
}

// setGeneratedEnv applies every entry of values, where an empty string means
// "not set" (viper treats an empty bound environment variable as absent). It
// returns a restore function so the next rapid case starts from the same outer
// environment even when a case fails mid-assertion.
func setGeneratedEnv(values map[string]string) func() {
	type snapshot struct {
		value string
		set   bool
	}
	saved := make(map[string]snapshot, len(values))
	for key := range values {
		value, ok := os.LookupEnv(key)
		saved[key] = snapshot{value: value, set: ok}
	}
	for key, value := range values {
		_ = os.Setenv(key, value)
	}
	return func() {
		for key, previous := range saved {
			if previous.set {
				_ = os.Setenv(key, previous.value)
				continue
			}
			_ = os.Unsetenv(key)
		}
	}
}

// TestConfigPrecedenceEnvFileDefaults covers B110/TASK-094/ISS-087: Load() did
// not read the discovered config file at all, so cmd/api silently ran on
// hardcoded defaults and every operator setting in config/aurora.toml was
// ignored. The property generates the file contents and the environment
// override for each layer and asserts the documented chain env > file >
// defaults for every key the loader exposes through both channels, plus
// file > default for the file-only keys.
func TestConfigPrecedenceEnvFileDefaults(t *testing.T) {
	resetViper()
	t.Cleanup(resetViper)
	setDevEnv(t)

	const (
		defaultHost  = "0.0.0.0"
		defaultPort  = 8080
		defaultLevel = "info"
		defaultLogs  = "./logs"
		defaultDB    = "./data/aurora.db"
	)

	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "aurora-config-property-")
		if err != nil {
			t.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()

		fileHost := "file-" + generatedConfigWord(t, "fileHost", 1, 12)
		filePort := rapid.IntRange(1, 65535).Draw(t, "filePort")
		fileLevel := generatedConfigWord(t, "fileLevel", 1, 10)
		fileLogPath := "./logs-" + generatedConfigWord(t, "fileLogPath", 1, 10)
		fileDBPath := "./data-" + generatedConfigWord(t, "fileDBPath", 1, 10) + ".db"
		fileKey := "file-key-" + generatedConfigWord(t, "fileKey", 1, 16)

		includeHost := rapid.Bool().Draw(t, "includeHost")
		includePort := rapid.Bool().Draw(t, "includePort")
		includeLevel := rapid.Bool().Draw(t, "includeLevel")
		includeLogPath := rapid.Bool().Draw(t, "includeLogPath")
		includeDBPath := rapid.Bool().Draw(t, "includeDBPath")

		envHostSet := rapid.Bool().Draw(t, "envHostSet")
		envPortSet := rapid.Bool().Draw(t, "envPortSet")
		envKeySet := rapid.Bool().Draw(t, "envKeySet")
		envHost := "env-" + generatedConfigWord(t, "envHost", 1, 12)
		envPort := rapid.IntRange(1, 65535).Draw(t, "envPort")
		envKey := "env-key-" + generatedConfigWord(t, "envKey", 1, 16)

		var content strings.Builder
		content.WriteString("[server]\n")
		if includeHost {
			fmt.Fprintf(&content, "host = %q\n", fileHost)
		}
		if includePort {
			fmt.Fprintf(&content, "port = %d\n", filePort)
		}
		content.WriteString("\n[log]\n")
		if includeLevel {
			fmt.Fprintf(&content, "level = %q\n", fileLevel)
		}
		if includeLogPath {
			fmt.Fprintf(&content, "path = %q\n", fileLogPath)
		}
		content.WriteString("\n[db]\n")
		if includeDBPath {
			fmt.Fprintf(&content, "path = %q\n", fileDBPath)
		}
		// The key is always in the file so the dev-mode generator never runs
		// and the expected value is fully determined by the generated case.
		fmt.Fprintf(&content, "\n[api]\nkey = %q\n", fileKey)

		filePath := filepath.Join(dir, "aurora.toml")
		if err := os.WriteFile(filePath, []byte(content.String()), 0o600); err != nil {
			t.Fatalf("write config file: %v", err)
		}

		envValues := map[string]string{
			"HOME":               dir,
			"AURORA_SERVER_HOST": "",
			"AURORA_SERVER_PORT": "",
			"AURORA_API_KEY":     "",
		}
		if envHostSet {
			envValues["AURORA_SERVER_HOST"] = envHost
		}
		if envPortSet {
			envValues["AURORA_SERVER_PORT"] = fmt.Sprintf("%d", envPort)
		}
		if envKeySet {
			envValues["AURORA_API_KEY"] = envKey
		}
		restoreEnv := setGeneratedEnv(envValues)
		defer restoreEnv()

		viper.Reset()
		// Exercise both loader entry points: the discovery order Load() uses
		// (the path B110 regressed) and the explicit --config file LoadFile()
		// uses (they must agree on the precedence).
		explicit := rapid.Bool().Draw(t, "explicitFile")
		var cfg *Config
		if explicit {
			cfg, err = LoadFile(filePath)
		} else {
			cfg, err = Load()
		}
		if err != nil {
			t.Fatalf("load generated config (explicit=%v): %v", explicit, err)
		}

		wantHost := defaultHost
		if includeHost {
			wantHost = fileHost
		}
		if envHostSet {
			wantHost = envHost
		}
		if cfg.Server.Host != wantHost {
			t.Fatalf("server.host = %q, want %q (file=%v env=%v)", cfg.Server.Host, wantHost, includeHost, envHostSet)
		}

		wantPort := defaultPort
		if includePort {
			wantPort = filePort
		}
		if envPortSet {
			wantPort = envPort
		}
		if cfg.Server.Port != wantPort {
			t.Fatalf("server.port = %d, want %d (file=%v env=%v)", cfg.Server.Port, wantPort, includePort, envPortSet)
		}

		wantLevel := defaultLevel
		if includeLevel {
			wantLevel = fileLevel
		}
		if cfg.Log.Level != wantLevel {
			t.Fatalf("log.level = %q, want %q (file=%v)", cfg.Log.Level, wantLevel, includeLevel)
		}

		wantLogPath := defaultLogs
		if includeLogPath {
			wantLogPath = fileLogPath
		}
		if cfg.Log.Path != wantLogPath {
			t.Fatalf("log.path = %q, want %q (file=%v)", cfg.Log.Path, wantLogPath, includeLogPath)
		}

		wantDBPath := defaultDB
		if includeDBPath {
			wantDBPath = fileDBPath
		}
		if cfg.DB.Path != wantDBPath {
			t.Fatalf("db.path = %q, want %q (file=%v)", cfg.DB.Path, wantDBPath, includeDBPath)
		}

		wantKey := fileKey
		if envKeySet {
			wantKey = envKey
		}
		if cfg.API.Key != wantKey {
			t.Fatalf("api.key = %q, want %q (env=%v)", cfg.API.Key, wantKey, envKeySet)
		}
	})
}
