//go:build !windows

package logger

import (
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	"github.com/spf13/viper"
)

// B036 ("CLI/API 日志权限过宽，可能泄露密钥"): a log directory or file left by an
// older release (or a permissive umask) stayed world-readable because
// os.OpenFile's perm argument is ignored for an existing file and MkdirAll does
// not repair an existing directory. The property generates the pre-existing
// directory and file modes and asserts Init leaves both owner-only no matter
// what it found. Generating the found modes is what separates this from the
// fixed 0755→0700 regression: an implementation that only tightens one
// specific legacy mode fails for the others.

func TestInitTightensGeneratedPreExistingLogPermissions(t *testing.T) {
	t.Cleanup(viper.Reset)
	t.Cleanup(Close)

	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp("", "aurora-log-perm-*")
		if err != nil {
			t.Fatalf("mkdtemp: %v", err)
		}
		defer func() {
			Close()
			_ = os.RemoveAll(tmp)
		}()

		dirMode := rapid.SampledFrom([]os.FileMode{
			0o700, 0o711, 0o750, 0o755, 0o770, 0o775, 0o777,
		}).Draw(t, "preExistingDirMode")
		fileMode := rapid.SampledFrom([]os.FileMode{
			0o600, 0o640, 0o644, 0o660, 0o664, 0o666,
		}).Draw(t, "preExistingFileMode")
		hasPreExistingFile := rapid.Bool().Draw(t, "hasPreExistingFile")

		logDir := filepath.Join(tmp, "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatalf("create log dir: %v", err)
		}
		if err := os.Chmod(logDir, dirMode); err != nil {
			t.Fatalf("set log dir mode %o: %v", dirMode, err)
		}
		logPath := filepath.Join(logDir, "aurora.log")
		if hasPreExistingFile {
			if err := os.WriteFile(logPath, []byte("pre-existing log line\n"), 0o600); err != nil {
				t.Fatalf("write pre-existing log file: %v", err)
			}
			if err := os.Chmod(logPath, fileMode); err != nil {
				t.Fatalf("set log file mode %o: %v", fileMode, err)
			}
		}

		viper.Set("log.level", "info")
		viper.Set("log.path", logDir)
		Init()

		dirInfo, err := os.Stat(logDir)
		if err != nil {
			t.Fatalf("stat log dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("log dir mode after Init = %o, want 700; pre-existing dir mode was %o",
				got, dirMode)
		}
		fileInfo, err := os.Stat(logPath)
		if err != nil {
			t.Fatalf("stat log file: %v", err)
		}
		if got := fileInfo.Mode().Perm(); got != 0o600 {
			t.Fatalf("log file mode after Init = %o, want 600; pre-existing file mode was %o",
				got, fileMode)
		}
	})
}
