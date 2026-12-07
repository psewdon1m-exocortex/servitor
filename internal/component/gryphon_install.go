package component

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"servitor/internal/config"
	"servitor/internal/release"
	"servitor/internal/releaseauth"
	"strings"
	"sync"
	"syscall"
	"time"
)

// InitializeGryphon reuses a healthy per-host installation and preserves bindings.
func InitializeGryphon(runtime config.Runtime, headID string) (string, error) {
	unlock, err := lockGryphonInstall()
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := requireNoGryphonTransaction(runtime); err != nil {
		return "", err
	}
	var head config.HeadConfig
	if headID != "" {
		head, err = config.LoadHead(runtime, headID)
		if err != nil {
			return "", err
		}
		if !ConsumesHelper(head.Service, "gryphon") {
			return "", errors.New("this head does not consume Gryphon")
		}
	}
	if gryphonInstallationComplete() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// Do not restart a healthy daemon when attaching another head.
		if err := gryphonHealth(ctx); err != nil {
			if err = restartGryphon(ctx); err != nil {
				return "", err
			}
		}
		version, err := installedGryphonVersion()
		if err == nil && head.Service == "mastermind" && !runtime.DryRun {
			err = enrollMastermindGryphon()
		}
		return version, err
	}
	check, err := CheckGryphon(runtime, headID, "0.0.0")
	if err != nil {
		return "", err
	}
	if !check.UpdateAvailable {
		return "", errors.New("no trusted Gryphon release is available")
	}
	if err := updateGryphon(runtime, headID, check.AvailableVersion); err != nil {
		return "", err
	}
	if head.Service == "mastermind" && !runtime.DryRun {
		if err := enrollMastermindGryphon(); err != nil {
			return "", err
		}
	}
	return check.AvailableVersion, nil
}

var gryphonUpdateLock sync.Mutex

func lockGryphonInstall() (func(), error) {
	if !gryphonUpdateLock.TryLock() {
		return nil, errors.New("a Gryphon update is already running")
	}
	lock, err := os.OpenFile("/run/exocortex/gryphon-update.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		gryphonUpdateLock.Unlock()
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		gryphonUpdateLock.Unlock()
		return nil, fmt.Errorf("cannot lock the Gryphon installation: %w", err)
	}
	return func() {
		_ = lock.Close()
		gryphonUpdateLock.Unlock()
	}, nil
}

func gryphonTransaction(cfg config.Runtime) string {
	return filepath.Join(cfg.StateDir, "gryphon-install")
}

func requireNoGryphonTransaction(cfg config.Runtime) error {
	if _, err := os.Lstat(gryphonTransaction(cfg)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return errors.New("An interrupted Gryphon transaction requires repair; run sudo servitor gryphon repair")
}

func beginFreshGryphon(ctx context.Context, cfg config.Runtime, manifest, archive string) error {
	stage, err := os.MkdirTemp(cfg.StateDir, ".gryphon-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, input := range []struct{ source, name string }{
		{manifest, "manifest.json"},
		{manifest + ".sig.json", "manifest.json.sig.json"},
		{archive, "app.tar.gz"},
	} {
		if err := copyFile(input.source, filepath.Join(stage, input.name), 0o600); err != nil {
			return err
		}
	}
	if err := syncGryphonDirectory(stage); err != nil {
		return err
	}
	if err := os.Rename(stage, gryphonTransaction(cfg)); err != nil {
		return err
	}
	if err := syncGryphonDirectory(cfg.StateDir); err != nil {
		return err
	}
	_, err = resumeFreshGryphon(ctx, cfg)
	return err
}

// RepairGryphon retries only the signed release recorded by an incomplete first install.
func RepairGryphon(cfg config.Runtime) (string, error) {
	unlock, err := lockGryphonInstall()
	if err != nil {
		return "", err
	}
	defer unlock()
	if cfg.DryRun {
		return "", errors.New("Gryphon repair requires a writable host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return resumeFreshGryphon(ctx, cfg)
}

func resumeFreshGryphon(ctx context.Context, cfg config.Runtime) (string, error) {
	journal := gryphonTransaction(cfg)
	info, err := os.Lstat(journal)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no interrupted Gryphon installation to repair")
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", errors.New("unsafe Gryphon installation journal")
	}
	body, err := os.ReadFile(filepath.Join(journal, "manifest.json"))
	if err != nil {
		return "", err
	}
	signature, err := os.ReadFile(filepath.Join(journal, "manifest.json.sig.json"))
	if err != nil {
		return "", err
	}
	trustDir := os.Getenv("EXOCORTEX_RELEASE_TRUST_DIR")
	if trustDir == "" {
		trustDir = "/etc/exocortex/release-trust"
	}
	key, err := os.ReadFile(filepath.Join(trustDir, "gryphon.pem"))
	if err != nil {
		return "", err
	}
	if err := releaseauth.VerifyBytes(body, signature, key); err != nil {
		return "", err
	}
	var manifest gryphonManifest
	platform := "linux-" + strings.Replace(runtime.GOARCH, "amd64", "x64", 1)
	if err := json.Unmarshal(body, &manifest); err != nil || manifest.Schema != "exocortex.gryphon.release.v1" ||
		manifest.Product != "gryphon-linux" || manifest.Runtime != platform || !release.Stable(manifest.Version) {
		return "", errors.New("invalid Gryphon installation manifest")
	}
	archive := filepath.Join(journal, "app.tar.gz")
	if err := verifySHA256(archive, manifest.SHA256); err != nil {
		return "", err
	}
	phase := filepath.Join(journal, "files-installed")
	if _, err := os.Lstat(phase); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(cfg.StateDir, ".gryphon-resume-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(stage)
		extracted := filepath.Join(stage, "app")
		if err := extractGryphonApp(archive, extracted, manifest.Version); err != nil {
			return "", err
		}
		if err := validatePreservedRuntimeUnit(filepath.Join(extracted, "packaging/linux/gryphon.service"), "gryphon"); err != nil {
			return "", err
		}
		if err := installFreshGryphon(ctx, extracted); err != nil {
			return "", err
		}
		// A crash before this marker safely repeats the idempotent installer.
		file, err := os.OpenFile(phase, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return "", err
		}
		if err := syncGryphonDirectory(journal); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if err := restartGryphon(ctx); err != nil {
		return "", err
	}
	if err := verifyRunningComponent("gryphon", manifest.Version); err != nil {
		return "", err
	}
	completed, err := os.MkdirTemp(cfg.StateDir, ".gryphon-completed-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(completed)
	if err := os.Rename(journal, filepath.Join(completed, "journal")); err != nil {
		return "", err
	}
	if err := syncGryphonDirectory(cfg.StateDir); err != nil {
		return "", err
	}
	return manifest.Version, nil
}

func syncGryphonDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func installFreshGryphon(ctx context.Context, extracted string) error {
	for _, name := range []string{"install.sh", "gryphon.service", "gryphonctl"} {
		if info, err := os.Stat(filepath.Join(extracted, "packaging", "linux", name)); err != nil || info.IsDir() {
			return errors.New("Gryphon release lacks installation files")
		}
	}
	if err := os.MkdirAll("/etc/gryphon", 0750); err != nil {
		return err
	}
	command := exec.CommandContext(ctx, "/bin/sh", "packaging/linux/install.sh")
	command.Dir = extracted
	if resolved, err := os.Readlink(gryphonUnit); err == nil && resolved == gryphonManagedUnit {
		command.Env = append(os.Environ(), "EXOCORTEX_PREPARED_HOST=true")
	}
	if err := command.Run(); err != nil {
		return fmt.Errorf("Gryphon installation failed; inspect the local installation journal: %w", err)
	}
	return nil
}
