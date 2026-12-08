package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"servitor/internal/config"
	"servitor/internal/state"
)

const oldBackupUnit = "neptune.service"
const newBackupUnit = "servitor-backup.service"

var backupClientID = regexp.MustCompile(`^client-[a-f0-9]{32}$`)

type backupAdoption struct {
	unitDir, stateDir, oldBinary, newBinary string
	unit                                    func(context.Context, ...string) (string, error)
	health                                  func(context.Context) (string, error)
	prepareKernel                           func(context.Context, string) error
	signedWorker                            []byte
}

type backupTransition struct {
	ClientID string `json:"client_id"`
	Link     string `json:"original_unit_link,omitempty"`
	Unit     []byte `json:"original_unit,omitempty"`
	Enabled  bool   `json:"original_enabled"`
}

// AdoptBackup moves an already enrolled worker from its legacy unit to Servitor.
// The first handoff runs the same executable bytes and leaves all state in place.
func AdoptBackup(ctx context.Context, runtime config.Runtime, rollback bool) error {
	return withBackupOperation(ctx, runtime, func(adoption backupAdoption) error {
		if err := adoption.checkNoPendingBackupUpgrade(); err != nil {
			return err
		}
		return adoption.run(ctx, rollback)
	})
}

func withBackupOperation(ctx context.Context, runtime config.Runtime, action func(backupAdoption) error) error {
	if os.Geteuid() != 0 {
		return errors.New("backup worker management requires root")
	}
	if runtime.DryRun {
		return errors.New("backup worker management requires a writable host")
	}
	locks := []string{"/run/lock/updater-install.lock", "/run/exocortex/neptune-update.lock"}
	for _, path := range locks {
		lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		info, err := lock.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return errors.New("backup worker operation lock must be a root-owned regular file")
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("installation or backup update is active: %w", err)
		}
	}
	stateDir, err := liveHostStateDir(ctx)
	if err != nil {
		return err
	}
	store, err := state.New(stateDir)
	if err != nil {
		return err
	}
	release, err := store.BeginOperation("")
	if err != nil {
		return err
	}
	defer release()

	adoption := backupAdoption{
		unitDir: "/etc/systemd/system", stateDir: stateDir,
		oldBinary: "/usr/local/lib/neptune/neptuned", newBinary: "/usr/local/lib/servitor/servitor-backupd",
		unit: func(ctx context.Context, args ...string) (string, error) {
			result, err := exec.CommandContext(ctx, "systemctl", args...).Output()
			return string(result), err
		},
		health: ReadBackupIdentity,
	}
	adoption.prepareKernel = func(ctx context.Context, unit string) error {
		environment, err := adoption.liveKernelEnvironment(ctx, unit)
		if err != nil {
			return err
		}
		current, err := readBackupHealth(ctx)
		if err != nil {
			return err
		}
		pending := current.KernelConfigured != nil && !*current.KernelConfigured
		return prepareBackupKernel("/etc/neptune", runtime, environment, backupKernelPreparation{allowPending: pending})
	}
	return action(adoption)
}

func liveHostStateDir(ctx context.Context) (string, error) {
	// The command's shell can differ from the daemon's EnvironmentFile.
	// Claim the operation lock used by the actual running host service.
	output, err := exec.CommandContext(ctx, "systemctl", "show", "--value", "--property=MainPID", "updater.service").Output()
	if err != nil {
		return "", fmt.Errorf("read the active host service PID: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || pid < 2 {
		return "", errors.New("the host service must be active to manage the backup worker")
	}
	environment, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return "", fmt.Errorf("read the active host service configuration: %w", err)
	}
	var stateDir string
	var canonical string
	for _, entry := range strings.Split(string(environment), "\x00") {
		key, value, _ := strings.Cut(entry, "=")
		value = strings.TrimSpace(value)
		if key == "UPDATER_STATE_DIR" && value != "" {
			stateDir = value
		}
		if key == "SERVITOR_STATE_DIR" {
			canonical = value
		}
	}
	if stateDir != "" && canonical != "" && filepath.Clean(canonical) != filepath.Clean(stateDir) {
		return "", errors.New("the active host service defines conflicting state directories")
	}
	if stateDir == "" {
		stateDir = canonical
	}
	if stateDir == "" {
		stateDir = "/var/lib/updater"
	}
	if !filepath.IsAbs(stateDir) {
		return "", errors.New("the active host service must use an absolute state directory")
	}
	return stateDir, nil
}

type backupHealth struct {
	Status           string `json:"status"`
	ClientID         string `json:"client_instance_id"`
	Version          string `json:"version"`
	KernelConfigured *bool  `json:"kernel_configured"`
}

// ReadBackupIdentity checks the worker's compatible health endpoint over its local socket.
func ReadBackupIdentity(ctx context.Context) (string, error) {
	health, err := readBackupHealth(ctx)
	return health.ClientID, err
}

// WaitBackupWorker tolerates the brief gap between systemd starting the
// process and the Unix listener becoming ready.
func WaitBackupWorker(ctx context.Context) (backupHealth, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		health, err := readBackupHealth(ctx)
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
			return health, err
		}
		select {
		case <-ctx.Done():
			return backupHealth{}, fmt.Errorf("backup worker socket did not become ready: %w", err)
		case <-ticker.C:
		}
	}
}

func readBackupHealth(ctx context.Context) (backupHealth, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/run/neptune/neptuned.sock")
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://backup.local/v1/health", nil)
	if err != nil {
		return backupHealth{}, err
	}
	response, err := (&http.Client{Transport: transport, Timeout: 2 * time.Second}).Do(request)
	if err != nil {
		return backupHealth{}, err
	}
	defer response.Body.Close()
	var result backupHealth
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&result) != nil || result.Status != "ok" || !backupClientID.MatchString(result.ClientID) {
		return backupHealth{}, errors.New("backup worker has no healthy durable identity")
	}
	return result, nil
}

func (a backupAdoption) run(ctx context.Context, rollback bool) (err error) {
	journal := filepath.Join(a.stateDir, "servitor-backup-adoption.json")
	committed := journal + ".committed"
	oldPath := filepath.Join(a.unitDir, oldBackupUnit)
	newPath := filepath.Join(a.unitDir, newBackupUnit)
	var previous backupTransition
	if data, readErr := os.ReadFile(journal); readErr == nil {
		if err := json.Unmarshal(data, &previous); err != nil || !backupClientID.MatchString(previous.ClientID) || (previous.Link == "") == (len(previous.Unit) == 0) {
			return errors.New("invalid backup adoption journal")
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if previous.ClientID != "" {
		if _, statErr := os.Stat(committed); statErr == nil && !rollback {
			target, err := os.Readlink(oldPath)
			if err != nil || target != newBackupUnit {
				return errors.New("legacy backup unit alias differs from committed adoption")
			}
			if _, err := a.unit(ctx, "is-active", "--quiet", newBackupUnit); err != nil {
				return fmt.Errorf("the adopted backup worker is inactive: %w", err)
			}
			return a.waitFor(ctx, previous.ClientID)
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if err := a.restore(ctx, previous, oldPath, newPath, journal, committed); err != nil || rollback {
			return err
		}
	} else if rollback {
		return errors.New("no backup adoption to roll back")
	}

	if _, err := a.unit(ctx, "is-active", "--quiet", oldBackupUnit); err != nil {
		return errors.New("the legacy backup worker must be active to verify its identity")
	}
	if _, err := os.Lstat(newPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the Servitor backup unit already exists outside the migration journal")
	}
	dropIns, err := a.unit(ctx, "show", "--value", "--property=DropInPaths", oldBackupUnit)
	if err != nil || dropIns != "\n" && dropIns != "" {
		return errors.New("inspect the legacy backup unit drop-ins before adopting a customized systemd service")
	}
	enabled, _ := a.unit(ctx, "is-enabled", oldBackupUnit)
	if enabled != "enabled\n" && enabled != "disabled\n" {
		return errors.New("legacy backup unit must have a durable enabled or disabled state")
	}

	clientID, err := a.health(ctx)
	if err != nil {
		return err
	}
	previous = backupTransition{ClientID: clientID, Enabled: enabled == "enabled\n"}
	info, err := os.Lstat(oldPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		previous.Link, err = os.Readlink(oldPath)
	} else if !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return errors.New("legacy backup unit is neither a regular unit nor an alias")
	}
	if err != nil {
		return err
	}
	legacyUnit, err := os.ReadFile(oldPath)
	if err != nil {
		return err
	}
	if previous.Link == "" {
		previous.Unit = legacyUnit
	}
	unit, err := adoptUnit(legacyUnit)
	if err != nil {
		return err
	}
	if err := a.prepareKernel(ctx, oldBackupUnit); err != nil {
		return err
	}
	installed := a.signedWorker
	if installed == nil {
		installed, err = os.ReadFile(a.oldBinary)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(a.newBinary), 0755); err != nil {
		return err
	}
	if err := writeAdoptionFile(a.newBinary, installed, 0755); err != nil {
		return err
	}
	data, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	if err := writeAdoptionFile(journal, data, 0600); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			recovery, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			err = errors.Join(err, a.restore(recovery, previous, oldPath, newPath, journal, committed))
		}
	}()
	if _, err := a.unit(ctx, "stop", oldBackupUnit); err != nil {
		return err
	}
	if _, err := a.unit(ctx, "disable", oldBackupUnit); err != nil {
		return err
	}
	if err := writeAdoptionFile(newPath, unit, 0644); err != nil {
		return err
	}
	if err := replaceUnitLink(oldPath, newBackupUnit); err != nil {
		return err
	}
	if _, err := a.unit(ctx, "daemon-reload"); err != nil {
		return err
	}
	if previous.Enabled {
		if _, err := a.unit(ctx, "enable", newBackupUnit); err != nil {
			return err
		}
	}
	if _, err := a.unit(ctx, "start", newBackupUnit); err != nil {
		return err
	}
	if err := a.waitFor(ctx, previous.ClientID); err != nil {
		return err
	}
	return writeAdoptionFile(committed, nil, 0600)
}

func adoptUnit(legacy []byte) ([]byte, error) {
	const original = "ExecStart=/usr/local/lib/neptune/neptuned"
	const replacement = "ExecStart=/usr/local/lib/servitor/servitor-backupd"
	lines := strings.Split(string(legacy), "\n")
	execFound := false
	for index, line := range lines {
		if strings.HasPrefix(line, "Description=") {
			lines[index] = "Description=Exocortex Servitor backup worker"
		}
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		if execFound || line != original && !strings.HasPrefix(line, original+" ") {
			return nil, errors.New("legacy backup unit has an unexpected executable")
		}
		lines[index] = replacement + strings.TrimPrefix(line, original)
		execFound = true
	}
	if !execFound {
		return nil, errors.New("legacy backup unit has no executable")
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func (a backupAdoption) restore(ctx context.Context, previous backupTransition, oldPath, newPath, journal, committed string) error {
	if _, err := os.Lstat(newPath); err == nil {
		for _, operation := range []string{"stop", "disable"} {
			if _, err := a.unit(ctx, operation, newBackupUnit); err != nil {
				return fmt.Errorf("restore backup unit: %w", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if previous.Link != "" {
		if err := replaceUnitLink(oldPath, previous.Link); err != nil {
			return err
		}
	} else if err := writeAdoptionFile(oldPath, previous.Unit, 0644); err != nil {
		return err
	}
	if err := os.Remove(newPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := a.unit(ctx, "daemon-reload"); err != nil {
		return err
	}
	if previous.Enabled {
		if _, err := a.unit(ctx, "enable", oldBackupUnit); err != nil {
			return err
		}
	}
	if _, err := a.unit(ctx, "start", oldBackupUnit); err != nil {
		return err
	}
	if err := a.waitFor(ctx, previous.ClientID); err != nil {
		return err
	}
	for _, file := range []string{committed, journal} {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (a backupAdoption) waitFor(ctx context.Context, expected string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	timer := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	for {
		identity, err := a.health(ctx)
		if err == nil {
			if identity != expected {
				return errors.New("backup worker reported a different Saturn client identity")
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("backup worker did not become ready: %w", err)
		case <-timer.C:
		}
	}
}

func writeAdoptionFile(path string, body []byte, mode os.FileMode) error {
	return writeAdoptionFileOwned(path, body, mode, nil)
}

func writeAdoptionFileOwned(path string, body []byte, mode os.FileMode, owner *syscall.Stat_t) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".servitor-adoption-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if owner != nil {
		if err := file.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			file.Close()
			return err
		}
	}
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return err
	}
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func replaceUnitLink(path, target string) error {
	temporary := path + ".servitor-adoption"
	if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	defer os.Remove(temporary)
	return os.Rename(temporary, path)
}
