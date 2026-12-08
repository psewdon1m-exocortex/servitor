package migration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"servitor/internal/config"
	"servitor/internal/releaseauth"
)

type backupInstall struct {
	backupAdoption
	runtime        config.Runtime
	configDir      string
	workerStateDir string
	preparedUnit   string
}

// InstallBackupPayload provisions a clean prepared host, adopts the running
// legacy worker with the signed replacement, or reuses a healthy Servitor worker.
func InstallBackupPayload(ctx context.Context, cfg config.Runtime, directory string) error {
	return withBackupOperation(ctx, cfg, func(adoption backupAdoption) error {
		if err := adoption.checkNoPendingBackupUpgrade(); err != nil {
			return err
		}
		payload, err := releaseauth.ReadServitorBackupPayload(directory, "/etc/exocortex/release-trust", "linux-"+runtime.GOARCH)
		if err != nil {
			return err
		}
		installer := backupInstall{
			backupAdoption: adoption,
			runtime:        cfg,
			configDir:      "/etc/neptune",
			workerStateDir: "/var/lib/neptune",
			preparedUnit:   "/etc/exocortex/units/neptune.service",
		}
		return installer.run(ctx, payload)
	})
}

func (i backupInstall) run(ctx context.Context, payload releaseauth.BackupPayload) error {
	pending := filepath.Join(i.stateDir, "servitor-backup-install.pending")
	current, err := os.ReadFile(pending)
	if err == nil {
		if string(current) != payload.Manifest.SHA256 {
			return errors.New("resume the interrupted backup installation with the original signed payload")
		}
		return i.installFresh(ctx, payload, pending)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	adoptionJournal := filepath.Join(i.stateDir, "servitor-backup-adoption.json")
	if _, err := os.Lstat(adoptionJournal); err == nil {
		i.signedWorker = payload.Worker
		return i.backupAdoption.run(ctx, false)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	alias, err := os.Readlink(filepath.Join(i.unitDir, oldBackupUnit))
	if err == nil && (alias == newBackupUnit || alias == filepath.Join(i.unitDir, newBackupUnit)) {
		if _, err := i.unit(ctx, "is-active", "--quiet", newBackupUnit); err != nil {
			return fmt.Errorf("the configured Servitor backup worker is inactive: %w", err)
		}
		_, err = i.health(ctx)
		return err
	}

	if _, err := os.Lstat(i.oldBinary); err == nil {
		i.signedWorker = payload.Worker
		return i.backupAdoption.run(ctx, false)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := i.checkFreshHost(ctx); err != nil {
		return err
	}
	return i.installFresh(ctx, payload, pending)
}

func (i backupInstall) checkFreshHost(ctx context.Context) error {
	for _, unit := range []string{oldBackupUnit, newBackupUnit} {
		state, err := i.unit(ctx, "show", "--value", "--property=LoadState", unit)
		if err != nil || strings.TrimSpace(state) != "not-found" {
			return fmt.Errorf("inspect the existing %s definition before installing the backup worker", unit)
		}
	}
	for _, path := range []string{i.newBinary, filepath.Join(i.unitDir, newBackupUnit)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect the existing backup worker file %s before installation", path)
		}
	}
	contents, err := os.ReadDir(i.workerStateDir)
	if err != nil {
		return fmt.Errorf("prepare the host with the Servitor installer first: %w", err)
	}
	if len(contents) > 0 {
		return errors.New("existing backup state requires the original worker or an explicit restore")
	}
	return i.checkPreparedAlias(false)
}

func (i backupInstall) checkPreparedAlias(resuming bool) error {
	path := filepath.Join(i.unitDir, oldBackupUnit)
	alias, err := os.Readlink(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		if alias == i.preparedUnit {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		if resuming && alias == newBackupUnit {
			return nil
		}
	}
	return errors.New("inspect the existing backup worker unit before changing its compatibility alias")
}

func (i backupInstall) installFresh(ctx context.Context, payload releaseauth.BackupPayload, pending string) error {
	if err := i.checkPreparedAlias(true); err != nil {
		return err
	}
	if info, err := os.Lstat(i.configDir); err != nil || !info.IsDir() {
		return errors.New("the prepared backup configuration directory must be a regular directory")
	}
	if err := prepareBackupKernel(i.configDir, i.runtime, nil, backupKernelPreparation{allowPending: true}); err != nil {
		return err
	}
	if err := writeAdoptionFile(pending, []byte(payload.Manifest.SHA256), 0600); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(i.newBinary), 0755); err != nil {
		return err
	}
	for _, member := range []struct {
		path     string
		body     []byte
		mode     os.FileMode
		preserve bool
	}{
		{i.newBinary, payload.Worker, 0755, false},
		{filepath.Join(i.configDir, "appsettings.json"), payload.Settings, 0644, true},
		{filepath.Join(i.unitDir, newBackupUnit), payload.Unit, 0644, false},
	} {
		if err := writeBackupMember(member.path, member.body, member.mode, member.preserve); err != nil {
			return err
		}
	}

	// Register the alias before loading either name. Adding it to an already
	// active unit can cause systemd to resolve the prepared stub separately.
	if err := i.checkPreparedAlias(true); err != nil {
		return err
	}
	if err := replaceUnitLink(filepath.Join(i.unitDir, oldBackupUnit), newBackupUnit); err != nil {
		return err
	}
	if _, err := i.unit(ctx, "daemon-reload"); err != nil {
		return err
	}
	if _, err := i.unit(ctx, "start", newBackupUnit); err != nil {
		return err
	}

	// Keep the journal and written files on a failed first start. A retry
	// reuses them and preserves any identity generated during initialization.
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := i.health(probe); err == nil {
			break
		}
		select {
		case <-probe.Done():
			return fmt.Errorf("the backup worker did not become healthy: %w", probe.Err())
		case <-ticker.C:
		}
	}

	if _, err := i.unit(ctx, "enable", newBackupUnit); err != nil {
		return err
	}
	return os.Remove(pending)
}

func writeBackupMember(path string, body []byte, mode os.FileMode, preserve bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return writeAdoptionFile(path, body, mode)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular backup worker file %s", path)
	}
	if preserve {
		return nil
	}
	if info.Size() != int64(len(body)) || info.Mode().Perm() != mode {
		return fmt.Errorf("existing backup worker file does not match the pending installation: %s", path)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, body) {
		return fmt.Errorf("existing backup worker file does not match the pending installation: %s", path)
	}
	return nil
}
