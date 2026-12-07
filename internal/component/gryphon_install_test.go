package component

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"servitor/internal/config"
)

func TestGryphonInstallGuardSurvivesInterruptedSetup(t *testing.T) {
	cfg := config.Runtime{StateDir: t.TempDir()}
	if err := requireNoGryphonTransaction(cfg); err != nil {
		t.Fatal(err)
	}
	journal := gryphonTransaction(cfg)
	if err := os.Mkdir(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := requireNoGryphonTransaction(cfg); err == nil || !strings.Contains(err.Error(), "requires repair") {
		t.Fatalf("another install was allowed to use an interrupted transaction: %v", err)
	}
	if err := os.Rename(journal, filepath.Join(cfg.StateDir, "completed")); err != nil {
		t.Fatal(err)
	}
	if err := requireNoGryphonTransaction(cfg); err != nil {
		t.Fatal(err)
	}
}
