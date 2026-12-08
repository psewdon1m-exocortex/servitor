package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const originalClientID = "client-1234567890abcdef1234567890abcdef"
const legacyTestUnit = "[Unit]\nDescription=Legacy worker\n[Service]\nExecStart=/usr/local/lib/neptune/neptuned --contentRoot /etc/neptune\nEnvironmentFile=-/etc/neptune/neptune.env\n"

func TestBackupAdoptionPreservesStateAndRestoresOriginalUnit(t *testing.T) {
	adoption, active := adoptionFixture(t, false)
	ctx := context.Background()
	if err := adoption.run(ctx, false); err != nil {
		t.Fatal(err)
	}
	if *active != newBackupUnit {
		t.Fatalf("active unit = %q", *active)
	}
	if target, err := os.Readlink(filepath.Join(adoption.unitDir, oldBackupUnit)); err != nil || target != newBackupUnit {
		t.Fatalf("legacy unit alias = %q, %v", target, err)
	}
	assertAdoptionFile(t, adoption.newBinary, "installed legacy worker")
	assertAdoptionFile(t, filepath.Join(adoption.unitDir, newBackupUnit), "[Unit]\nDescription=Exocortex Servitor backup worker\n[Service]\nExecStart=/usr/local/lib/servitor/servitor-backupd --contentRoot /etc/neptune\nEnvironmentFile=-/etc/neptune/neptune.env\n")
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "client-instance-id"), originalClientID)
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "neptune.db"), "queued backup journal")
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "neptune.db-wal"), "in-flight update")
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "projects.json"), "legacy token references")
	if err := adoption.run(ctx, false); err != nil || *active != newBackupUnit {
		t.Fatalf("repeat adoption = %q, %v", *active, err)
	}

	if err := adoption.run(ctx, true); err != nil {
		t.Fatal(err)
	}
	if *active != oldBackupUnit {
		t.Fatalf("active unit after rollback = %q", *active)
	}
	assertAdoptionFile(t, filepath.Join(adoption.unitDir, oldBackupUnit), legacyTestUnit)
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "neptune.db-wal"), "in-flight update")
}

func TestBackupAdoptionRejectsChangedIdentityAndRestoresUnit(t *testing.T) {
	adoption, active := adoptionFixture(t, true)
	err := adoption.run(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "different Saturn client identity") {
		t.Fatalf("adoption error = %v", err)
	}
	if *active != oldBackupUnit {
		t.Fatalf("active unit after failed adoption = %q", *active)
	}
	assertAdoptionFile(t, filepath.Join(adoption.unitDir, oldBackupUnit), legacyTestUnit)
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "projects.json"), "legacy token references")
}

func adoptionFixture(t *testing.T, changeIdentity bool) (backupAdoption, *string) {
	t.Helper()
	root := t.TempDir()
	unitDir := filepath.Join(root, "units")
	stateDir := filepath.Join(root, "state")
	for _, path := range []string{unitDir, stateDir} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	oldBinary := filepath.Join(root, "legacy")
	for path, body := range map[string]string{
		oldBinary:                                     "installed legacy worker",
		filepath.Join(unitDir, oldBackupUnit):         legacyTestUnit,
		filepath.Join(stateDir, "client-instance-id"): originalClientID,
		filepath.Join(stateDir, "neptune.db"):         "queued backup journal",
		filepath.Join(stateDir, "neptune.db-wal"):     "in-flight update",
		filepath.Join(stateDir, "projects.json"):      "legacy token references",
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	active := oldBackupUnit
	return backupAdoption{
		unitDir: unitDir, stateDir: stateDir, oldBinary: oldBinary, newBinary: filepath.Join(root, "lib", "servitor-backupd"),
		unit: func(_ context.Context, args ...string) (string, error) {
			switch args[0] {
			case "show":
				return "\n", nil
			case "is-enabled":
				return "enabled\n", nil
			case "is-active":
				if active != args[2] {
					return "", errors.New("inactive")
				}
			case "stop":
				if active == args[1] {
					active = ""
				}
			case "start":
				if active != "" && active != args[1] {
					t.Fatalf("attempted to start %s while %s was active", args[1], active)
				}
				active = args[1]
			}
			return "", nil
		},
		prepareKernel: func(context.Context, string) error { return nil },
		health: func(context.Context) (string, error) {
			if active == "" {
				return "", errors.New("no active worker")
			}
			if changeIdentity && active == newBackupUnit {
				return "client-00000000000000000000000000000000", nil
			}
			return originalClientID, nil
		},
	}, &active
}

func assertAdoptionFile(t *testing.T, path string, expected string) {
	t.Helper()
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != expected {
		t.Fatalf("%s = %q, %v", path, actual, err)
	}
}
