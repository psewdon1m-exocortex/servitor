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

func TestSignedBackupInstallationKeepsPreparedConfiguration(t *testing.T) {
	installer, calls := coldBackupFixture(t)
	appsettings := filepath.Join(installer.configDir, "appsettings.json")
	const settings = `{"Neptune":{"KernelOrigin":"https://operator.example","MaxParallelProjects":8}}`
	if err := os.WriteFile(appsettings, []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	payload := backupTestPayload()
	if err := installer.run(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	assertAdoptionFile(t, appsettings, settings)
	if _, err := os.Stat(filepath.Join(installer.configDir, "neptune.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicit appsettings origin should be left in place: %v", err)
	}
	assertAdoptionFile(t, installer.newBinary, "signed worker")
	assertAdoptionFile(t, filepath.Join(installer.unitDir, newBackupUnit), "signed unit")
	if target, err := os.Readlink(filepath.Join(installer.unitDir, oldBackupUnit)); err != nil || target != newBackupUnit {
		t.Fatalf("backup alias = %q, %v", target, err)
	}
	if err := installer.run(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"start", "enable"} {
		if (*calls)[command] != 1 {
			t.Fatalf("calls to %s = %d, want one", command, (*calls)[command])
		}
	}
}

func TestSignedBackupCleanInstallUsesHostOriginWithDedicatedToken(t *testing.T) {
	installer, calls := coldBackupFixture(t)
	credential := filepath.Join(installer.configDir, "kernel.token")
	if err := os.Remove(credential); err != nil {
		t.Fatal(err)
	}
	if err := installer.run(context.Background(), backupTestPayload()); err == nil ||
		!strings.Contains(err.Error(), "dedicated Kernel token") || (*calls)["start"] != 0 {
		t.Fatalf("install without a worker credential returned %v; calls = %v", err, *calls)
	}
	if _, err := os.Stat(filepath.Join(installer.stateDir, "servitor-backup-install.pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight must complete before recording an installation: %v", err)
	}
	if err := os.WriteFile(credential, []byte("original-scoped-credential"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installer.run(context.Background(), backupTestPayload()); err != nil {
		t.Fatal(err)
	}
	assertAdoptionFile(t, filepath.Join(installer.configDir, "neptune.env"), "Neptune__KernelOrigin=\"https://host-kernel.example\"\n")
	assertAdoptionFile(t, credential, "original-scoped-credential")
}

func TestInterruptedSignedBackupInstallationResumesSamePayload(t *testing.T) {
	installer, calls := coldBackupFixture(t)
	unit := installer.unit
	installer.unit = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "start" {
			return "", errors.New("interrupted first start")
		}
		return unit(ctx, args...)
	}
	payload := backupTestPayload()
	ctx := context.Background()
	if err := installer.run(ctx, payload); err == nil {
		t.Fatal("expected first start to fail")
	}
	pending := filepath.Join(installer.stateDir, "servitor-backup-install.pending")
	assertAdoptionFile(t, pending, payload.Manifest.SHA256)
	other := payload
	other.Manifest.SHA256 = strings.Repeat("b", 64)
	if err := installer.run(ctx, other); err == nil || !strings.Contains(err.Error(), "original signed payload") {
		t.Fatalf("changing the pending payload returned %v", err)
	}
	installer.unit = unit
	if err := installer.run(ctx, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) || (*calls)["start"] != 1 {
		t.Fatalf("retry did not finish: pending=%v, calls=%v", err, *calls)
	}
}

func TestSignedBackupAdoptionUsesCanonicalWorkerAndKeepsIdentity(t *testing.T) {
	adoption, active := adoptionFixture(t, false)
	installer := backupInstall{backupAdoption: adoption}
	if err := installer.run(context.Background(), backupTestPayload()); err != nil {
		t.Fatal(err)
	}
	if *active != newBackupUnit {
		t.Fatalf("active unit = %q", *active)
	}
	assertAdoptionFile(t, adoption.newBinary, "signed worker")
	assertAdoptionFile(t, adoption.oldBinary, "installed legacy worker")
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "projects.json"), "legacy token references")
	if err := adoption.run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if *active != oldBackupUnit {
		t.Fatalf("active unit after rollback = %q", *active)
	}
	assertAdoptionFile(t, filepath.Join(adoption.stateDir, "client-instance-id"), originalClientID)
}

func TestSignedBackupInstallationPreservesOrphanedWorkerState(t *testing.T) {
	installer, calls := coldBackupFixture(t)
	state := filepath.Join(installer.workerStateDir, "projects.json")
	if err := os.WriteFile(state, []byte("existing registration"), 0600); err != nil {
		t.Fatal(err)
	}
	err := installer.run(context.Background(), backupTestPayload())
	if err == nil || !strings.Contains(err.Error(), "existing backup state") || (*calls)["start"] != 0 {
		t.Fatalf("orphaned state install error = %v; calls = %v", err, *calls)
	}
	assertAdoptionFile(t, state, "existing registration")
}

func coldBackupFixture(t *testing.T) (backupInstall, *map[string]int) {
	t.Helper()
	root := t.TempDir()
	i := backupInstall{
		backupAdoption: backupAdoption{
			unitDir: filepath.Join(root, "units"), stateDir: filepath.Join(root, "host-state"),
			oldBinary: filepath.Join(root, "old-binary"), newBinary: filepath.Join(root, "lib", "servitor-backupd"),
			health:        func(context.Context) (string, error) { return originalClientID, nil },
			prepareKernel: func(context.Context, string) error { return nil },
		},
		runtime:   config.Runtime{HostConfigPath: filepath.Join(root, "host.json")},
		configDir: filepath.Join(root, "config"), workerStateDir: filepath.Join(root, "worker-state"),
		preparedUnit: filepath.Join(root, "prepared-unit"),
	}
	for _, dir := range []string{i.unitDir, i.stateDir, i.configDir, i.workerStateDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.SaveHost(i.runtime, config.HostConfig{KernelURL: "https://host-kernel.example"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(i.configDir, "kernel.token"), []byte("fixture-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(i.preparedUnit, filepath.Join(i.unitDir, oldBackupUnit)); err != nil {
		t.Fatal(err)
	}
	calls := make(map[string]int)
	i.unit = func(_ context.Context, args ...string) (string, error) {
		calls[args[0]]++
		if args[0] == "show" {
			return "not-found\n", nil
		}
		return "", nil
	}
	return i, &calls
}

func backupTestPayload() releaseauth.BackupPayload {
	return releaseauth.BackupPayload{
		Manifest: releaseauth.ServitorManifest{SHA256: strings.Repeat("a", 64)},
		Worker:   []byte("signed worker"), Settings: []byte(`{"Neptune":{}}`), Unit: []byte("signed unit"),
	}
}
