package properties

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"

	"github.com/pplmx/aurora/internal/app/container"
)

// newHarness opens the real composition root over a private SQLite file. The
// property tests drive the same repositories, transaction manager, replay
// protection and ledger wiring production uses; a fake repository would not
// exercise the atomic primitives the historical defects were fixed in.
func newHarness(t *testing.T) *container.Container {
	t.Helper()
	dir := t.TempDir()
	viper.Reset()
	t.Cleanup(viper.Reset)
	viper.Set("db.path", filepath.Join(dir, "aurora.db"))

	harness, err := container.Open()
	if err != nil {
		t.Fatalf("open container: %v", err)
	}
	t.Cleanup(func() {
		if err := harness.Close(); err != nil {
			t.Errorf("close container: %v", err)
		}
	})
	return harness
}

// testTB is the subset of testing.T and rapid.T the fixture helpers need, so a
// plain concurrency test and a generated property case can share them.
type testTB interface {
	Helper()
	Fatalf(string, ...any)
}
