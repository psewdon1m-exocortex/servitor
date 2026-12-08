package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"servitor/internal/config"
	"servitor/internal/releaseauth"
)

func TestSignedBackupUpgradePreservesRegistrationAndIsIdempotent(t *testing.T) {
	u, payload, starts := backupUpgradeFixture(t)
	ctx := context.Background()
	registration := filepath.Join(filepath.Dir(u.stateDir), "registration")
	if err := os.WriteFile(registration, []byte("original credentials"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := u.run(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if err := u.run(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if *starts != 1 {
		t.Fatalf("expected a single restart, got %d", *starts)
	}
	assertAdoptionFile(t, registration, "original credentials")
	assertAdoptionFile(t, u.newBinary, "new worker")
	assertAdoptionFile(t, filepath.Join(u.unitDir, newBackupUnit), "new unit")
	if err := u.checkNoPendingBackupUpgrade(); err != nil {
		t.Fatal(err)
	}
	downgrade := payload
	downgrade.Manifest.Version = "0.1.20"
	if err := u.run(ctx, downgrade); err == nil || !strings.Contains(err.Error(), "newer signed release") {
		t.Fatalf("unexpected downgrade result: %v", err)
	}
}

func TestSignedBackupUpgradePreservesTheIncumbentKernelConfiguration(t *testing.T) {
	u, payload, starts := backupUpgradeFixture(t)
	dir := t.TempDir()
	env := filepath.Join(dir, "neptune.env")
	token := filepath.Join(dir, "existing.token")
	if err := os.WriteFile(env, []byte("# existing configuration\nNeptune__RegistryPath=/var/lib/neptune/projects.json\nNeptune__KernelOrigin=https://kernel.example.com\n"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("untouched scoped credential"), 0600); err != nil {
		t.Fatal(err)
	}
	u.prepareKernel = func(_ context.Context, unit string) error {
		if unit != newBackupUnit || *starts != 0 {
			t.Fatal("capture the existing unit environment before its replacement")
		}
		return prepareBackupKernel(dir, config.Runtime{}, map[string]string{
			backupKernelOriginKey: "https://incumbent.example",
			backupKernelTokenKey:  token,
		}, backupKernelPreparation{})
	}
	if err := u.run(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	assertAdoptionFile(t, env, "# existing configuration\nNeptune__RegistryPath=/var/lib/neptune/projects.json\n"+
		"Neptune__KernelOrigin=\"https://incumbent.example\"\nNeptune__KernelTokenFile=\""+token+"\"\n")
	assertAdoptionFile(t, token, "untouched scoped credential")
}

func TestSignedBackupUpgradeRollsBackUnexpectedIdentity(t *testing.T) {
	u, payload, starts := backupUpgradeFixture(t)
	status := u.status
	u.status = func(ctx context.Context) (backupHealth, error) {
		running, err := status(ctx)
		if running.Version == payload.Manifest.Version {
			running.ClientID = "client-ffffffffffffffffffffffffffffffff"
		}
		return running, err
	}
	err := u.run(context.Background(), payload)
	if err == nil || !strings.Contains(err.Error(), "previous version was restored") {
		t.Fatalf("expected an observed rollback, got %v", err)
	}
	if *starts != 2 {
		t.Fatalf("expected a candidate start and a rollback start, got %d", *starts)
	}
	assertAdoptionFile(t, u.newBinary, "old worker")
	assertAdoptionFile(t, filepath.Join(u.unitDir, newBackupUnit), "old unit")
	if err := u.checkNoPendingBackupUpgrade(); err != nil {
		t.Fatal(err)
	}
}

func TestSignedBackupUpgradeRecoversInterruptedReplacement(t *testing.T) {
	u, payload, starts := backupUpgradeFixture(t)
	journal := u.upgradeJournalPath()
	for name, value := range map[string]string{
		journal + ".worker": "old worker",
		journal + ".unit":   "old unit",
		journal:             `{"client_id":"` + originalClientID + `","version":"0.6.29"}`,
		u.newBinary:         "new worker",
	} {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.checkNoPendingBackupUpgrade(); err == nil {
		t.Fatal("a pending upgrade should block other backup lifecycle actions")
	}
	if err := u.run(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	if *starts != 2 {
		t.Fatalf("expected the interrupted update to restore before restarting the candidate, got %d starts", *starts)
	}
	assertAdoptionFile(t, u.newBinary, "new worker")
	assertAdoptionFile(t, filepath.Join(u.unitDir, newBackupUnit), "new unit")
	if err := u.checkNoPendingBackupUpgrade(); err != nil {
		t.Fatal(err)
	}
}

func backupUpgradeFixture(t *testing.T) (backupUpgrade, releaseauth.BackupPayload, *int) {
	t.Helper()
	installer, _ := coldBackupFixture(t)
	u := backupUpgrade{backupAdoption: installer.backupAdoption}
	unitPath := filepath.Join(u.unitDir, newBackupUnit)
	if err := replaceUnitLink(filepath.Join(u.unitDir, oldBackupUnit), newBackupUnit); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(u.newBinary), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.newBinary, []byte("old worker"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("old unit"), 0644); err != nil {
		t.Fatal(err)
	}
	payload := releaseauth.BackupPayload{
		Manifest: releaseauth.ServitorManifest{Version: "0.6.30"},
		Worker:   []byte("new worker"),
		Unit:     []byte("new unit"),
	}
	starts := 0
	active := true
	u.unit = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "is-active":
			if !active {
				return "", errors.New("inactive")
			}
		case "show":
			if args[2] == "--property=FragmentPath" {
				return unitPath + "\n", nil
			}
		case "stop":
			active = false
		case "start":
			starts++
			active = true
		}
		return "", nil
	}
	u.status = func(context.Context) (backupHealth, error) {
		body, err := os.ReadFile(u.newBinary)
		if err != nil {
			return backupHealth{}, err
		}
		version := "0.6.29"
		if string(body) == "new worker" {
			version = payload.Manifest.Version
		}
		return backupHealth{Status: "ok", ClientID: originalClientID, Version: version}, nil
	}
	return u, payload, &starts
}
