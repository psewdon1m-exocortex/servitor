package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"servitor/internal/config"
	"servitor/internal/release"
	"servitor/internal/releaseauth"
)

type backupUpgrade struct {
	backupAdoption
	status func(context.Context) (backupHealth, error)
}

type backupUpgradeJournal struct {
	ClientID string `json:"client_id"`
	Version  string `json:"version"`
}

func UpgradeBackupPayload(ctx context.Context, cfg config.Runtime, directory string) error {
	return withBackupOperation(ctx, cfg, func(adoption backupAdoption) error {
		payload, err := releaseauth.ReadServitorBackupPayload(directory, "/etc/exocortex/release-trust", "linux-"+runtime.GOARCH)
		if err != nil {
			return err
		}
		return (backupUpgrade{adoption, readBackupHealth}).run(ctx, payload)
	})
}

func (u backupUpgrade) run(ctx context.Context, payload releaseauth.BackupPayload) error {
	if _, err := os.Lstat(filepath.Join(u.stateDir, "servitor-backup-install.pending")); err == nil {
		return errors.New("finish the pending backup worker installation before upgrading")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	adoptionJournal := filepath.Join(u.stateDir, "servitor-backup-adoption.json")
	if _, err := os.Lstat(adoptionJournal); err == nil {
		if _, err := os.Lstat(adoptionJournal + ".committed"); err != nil {
			return fmt.Errorf("finish the pending backup worker adoption before upgrading: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	unitPath := filepath.Join(u.unitDir, newBackupUnit)
	alias, err := os.Readlink(filepath.Join(u.unitDir, oldBackupUnit))
	if err != nil || (alias != newBackupUnit && alias != unitPath) {
		return errors.New("a canonical Servitor backup unit and its compatibility alias are required")
	}
	journalPath := u.upgradeJournalPath()
	if data, err := os.ReadFile(journalPath); err == nil {
		var previous backupUpgradeJournal
		if err := json.Unmarshal(data, &previous); err != nil ||
			!backupClientID.MatchString(previous.ClientID) || !release.Stable(previous.Version) {
			return errors.New("invalid backup worker upgrade journal")
		}
		if err := u.restoreUpgrade(ctx, previous); err != nil {
			return fmt.Errorf("resume the interrupted backup worker rollback: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if _, err := u.unit(ctx, "is-active", "--quiet", newBackupUnit); err != nil {
		return fmt.Errorf("the existing Servitor backup worker must be active: %w", err)
	}
	if fragment, err := u.unit(ctx, "show", "--value", "--property=FragmentPath", newBackupUnit); err != nil || strings.TrimSpace(fragment) != unitPath {
		return errors.New("the effective backup worker unit is outside the managed systemd directory")
	}
	if dropIns, err := u.unit(ctx, "show", "--value", "--property=DropInPaths", newBackupUnit); err != nil || strings.TrimSpace(dropIns) != "" {
		return errors.New("review customized backup worker drop-ins before upgrading")
	}
	current, err := u.status(ctx)
	if err != nil {
		return err
	}
	if !release.Stable(current.Version) {
		return errors.New("the existing backup worker did not report a stable version")
	}
	previousWorker, err := readBackupUpgradeFile(u.newBinary, 192<<20)
	if err != nil {
		return err
	}
	previousUnit, err := readBackupUpgradeFile(unitPath, 1<<20)
	if err != nil {
		return err
	}
	if payload.Manifest.Version == current.Version && bytes.Equal(previousWorker, payload.Worker) && bytes.Equal(previousUnit, payload.Unit) {
		return nil
	}
	if !release.Upgrade(payload.Manifest.Version, current.Version) {
		return errors.New("backup worker upgrade requires a newer signed release")
	}
	if err := u.prepareKernel(ctx, newBackupUnit); err != nil {
		return err
	}
	previous := backupUpgradeJournal{ClientID: current.ClientID, Version: current.Version}
	record, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	for _, file := range []struct {
		path string
		body []byte
	}{
		{journalPath + ".worker", previousWorker},
		{journalPath + ".unit", previousUnit},
		{journalPath, record},
	} {
		if err := writeAdoptionFile(file.path, file.body, 0600); err != nil {
			return err
		}
	}

	if err := u.replaceUpgradeFiles(ctx, payload.Worker, payload.Unit); err != nil {
		return u.rollbackUpgrade(previous, err)
	}
	if err := u.waitForUpgrade(ctx, backupUpgradeJournal{ClientID: previous.ClientID, Version: payload.Manifest.Version}); err != nil {
		return u.rollbackUpgrade(previous, err)
	}
	return u.clearUpgradeJournal()
}

func (a backupAdoption) upgradeJournalPath() string {
	return filepath.Join(a.stateDir, "servitor-backup-upgrade.json")
}

func (a backupAdoption) checkNoPendingBackupUpgrade() error {
	if _, err := os.Lstat(a.upgradeJournalPath()); err == nil {
		return errors.New("an interrupted backup worker upgrade requires servitor backup upgrade with a signed payload")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (u backupUpgrade) rollbackUpgrade(previous backupUpgradeJournal, upgradeErr error) error {
	recovery, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := u.restoreUpgrade(recovery, previous); err != nil {
		return errors.Join(upgradeErr, fmt.Errorf("rollback failed: %w", err))
	}
	return fmt.Errorf("backup worker upgrade failed and the previous version was restored: %w", upgradeErr)
}

func (u backupUpgrade) restoreUpgrade(ctx context.Context, previous backupUpgradeJournal) error {
	journalPath := u.upgradeJournalPath()
	worker, err := readBackupUpgradeFile(journalPath+".worker", 192<<20)
	if err != nil {
		return err
	}
	unit, err := readBackupUpgradeFile(journalPath+".unit", 1<<20)
	if err != nil {
		return err
	}
	if err := u.replaceUpgradeFiles(ctx, worker, unit); err != nil {
		return err
	}
	if err := u.waitForUpgrade(ctx, previous); err != nil {
		return err
	}
	return u.clearUpgradeJournal()
}

func (u backupUpgrade) replaceUpgradeFiles(ctx context.Context, worker, unit []byte) error {
	if _, err := u.unit(ctx, "stop", newBackupUnit); err != nil {
		return fmt.Errorf("stop the backup worker: %w", err)
	}
	if err := writeAdoptionFile(u.newBinary, worker, 0755); err != nil {
		return err
	}
	if err := writeAdoptionFile(filepath.Join(u.unitDir, newBackupUnit), unit, 0644); err != nil {
		return err
	}
	if _, err := u.unit(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("reload the backup worker unit: %w", err)
	}
	if _, err := u.unit(ctx, "start", newBackupUnit); err != nil {
		return fmt.Errorf("start the backup worker: %w", err)
	}
	return nil
}

func (u backupUpgrade) waitForUpgrade(ctx context.Context, expected backupUpgradeJournal) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	timer := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	for {
		if running, err := u.status(ctx); err == nil {
			if running.ClientID != expected.ClientID || running.Version != expected.Version {
				return errors.New("backup worker reported an unexpected Saturn client identity or version")
			}
			_, err := u.unit(ctx, "is-active", "--quiet", newBackupUnit)
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("backup worker did not become ready after replacement: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func (u backupUpgrade) clearUpgradeJournal() error {
	journalPath := u.upgradeJournalPath()
	if err := os.Remove(journalPath); err != nil {
		return err
	}
	directory, err := os.Open(u.stateDir)
	if err != nil {
		return err
	}
	if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
		return err
	}
	return errors.Join(os.Remove(journalPath+".worker"), os.Remove(journalPath+".unit"))
}

func readBackupUpgradeFile(path string, limit int64) ([]byte, error) {
	file, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !file.Mode().IsRegular() || file.Size() < 1 || file.Size() > limit {
		return nil, fmt.Errorf("invalid backup worker upgrade file %s", filepath.Base(path))
	}
	return os.ReadFile(path)
}
