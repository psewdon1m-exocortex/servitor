package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"servitor/internal/config"
)

const (
	backupKernelOriginKey = "Neptune__KernelOrigin"
	backupKernelTokenKey  = "Neptune__KernelTokenFile"
)

type backupKernelPreparation struct {
	allowPending bool
	head         *config.HeadConfig
}

// prepareBackupKernel keeps explicit backup settings and the existing scoped
// credential. The host connection supplies only an origin when it is missing.
func prepareBackupKernel(dir string, runtime config.Runtime, incumbent map[string]string, preparation backupKernelPreparation) error {
	envPath := filepath.Join(dir, "neptune.env")
	info, err := os.Lstat(envPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return errors.New("the backup worker environment must be a regular file")
	}
	values := map[string]string{}
	if info != nil {
		values, err = config.ParseEnvFile(envPath)
		if err != nil {
			return fmt.Errorf("read backup worker environment: %w", err)
		}
	}

	var settings struct {
		Neptune struct {
			KernelOrigin    string
			KernelTokenFile string
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, "appsettings.json"))
	if err == nil {
		if err := json.Unmarshal(body, &settings); err != nil {
			return errors.New("the backup worker appsettings.json is invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	changes := map[string]string{}
	origin := values[backupKernelOriginKey]
	if unsetBackupOrigin(origin) {
		origin = incumbent[backupKernelOriginKey]
		if !unsetBackupOrigin(origin) {
			changes[backupKernelOriginKey] = origin
		} else {
			origin = settings.Neptune.KernelOrigin
		}
		if unsetBackupOrigin(origin) {
			if preparation.head != nil {
				origin = preparation.head.KernelURL
			} else {
				host, err := config.LoadHost(runtime)
				if err != nil {
					return fmt.Errorf("read the Servitor host Kernel connection: %w", err)
				}
				origin = host.KernelURL
			}
			changes[backupKernelOriginKey] = origin
		}
		if _, explicit := values[backupKernelOriginKey]; explicit {
			changes[backupKernelOriginKey] = origin
		}
	}
	if unsetBackupOrigin(origin) && preparation.allowPending {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil || unsetBackupOrigin(origin) || parsed.Scheme != "https" || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") || strings.ContainsAny(origin, " \t\r\n\\\"'") {
		return errors.New("configure a valid HTTPS Kernel origin in /etc/neptune/neptune.env or connect the Servitor host to Kernel")
	}

	token := values[backupKernelTokenKey]
	if token == "" {
		token = incumbent[backupKernelTokenKey]
		if token != "" {
			changes[backupKernelTokenKey] = token
		} else {
			token = settings.Neptune.KernelTokenFile
		}
	}
	if token == "" {
		token = filepath.Join(dir, "kernel.token")
	}
	if err := prepareBackupKernelToken(dir, token, parsed, preparation); err != nil {
		return err
	}
	if len(changes) == 0 {
		return nil
	}

	var current string
	var owner *syscall.Stat_t
	mode := os.FileMode(0600)
	if info != nil {
		raw, err := os.ReadFile(envPath)
		if err != nil {
			return err
		}
		current = string(raw)
		mode = info.Mode().Perm()
		owner = info.Sys().(*syscall.Stat_t)
	}
	var updated strings.Builder
	for _, line := range strings.SplitAfter(current, "\n") {
		key, _, _ := strings.Cut(line, "=")
		if _, replace := changes[strings.TrimSpace(key)]; !replace {
			updated.WriteString(line)
		}
	}
	if updated.Len() != 0 && !strings.HasSuffix(updated.String(), "\n") {
		updated.WriteByte('\n')
	}
	for _, key := range []string{backupKernelOriginKey, backupKernelTokenKey} {
		if value, ok := changes[key]; ok {
			fmt.Fprintf(&updated, "%s=\"%s\"\n", key, value)
		}
	}
	return writeAdoptionFileOwned(envPath, []byte(updated.String()), mode, owner)
}

func prepareBackupKernelToken(dir, token string, origin *url.URL, preparation backupKernelPreparation) error {
	missingCredential := errors.New("prepare the backup worker's existing or dedicated Kernel token at /etc/neptune/kernel.token or set Neptune__KernelTokenFile")
	if !filepath.IsAbs(token) || strings.ContainsAny(token, "\r\n\\\"'") {
		return missingCredential
	}
	credential, err := os.Stat(token)
	if err == nil {
		if !credential.Mode().IsRegular() || credential.Size() == 0 {
			return missingCredential
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return missingCredential
	}
	if preparation.allowPending {
		return nil
	}
	if preparation.head == nil || token != filepath.Join(dir, "kernel.token") {
		return missingCredential
	}

	headOrigin, err := url.Parse(preparation.head.KernelURL)
	if err != nil || headOrigin.Scheme != "https" || headOrigin.User != nil ||
		!strings.EqualFold(kernelAuthority(origin), kernelAuthority(headOrigin)) {
		return errors.New("the backup worker Kernel origin differs from the enrolling project's Kernel")
	}
	if _, err := os.Lstat(token); !errors.Is(err, os.ErrNotExist) {
		return missingCredential
	}
	if preparation.head.KernelServiceToken == "" {
		return missingCredential
	}
	group, err := user.LookupGroup("neptune")
	if err != nil {
		return fmt.Errorf("find the backup worker group: %w", err)
	}
	gid, err := strconv.ParseUint(group.Gid, 10, 32)
	if err != nil {
		return errors.New("invalid backup worker group")
	}
	return writeAdoptionFileOwned(token, []byte(preparation.head.KernelServiceToken), 0640, &syscall.Stat_t{Gid: uint32(gid)})
}

func kernelAuthority(origin *url.URL) string {
	return strings.TrimSuffix(origin.Host, ":443")
}

// BootstrapBackupKernel runs before redeeming the first project enrollment.
// The worker advertises pending configuration only while it has no projects.
func BootstrapBackupKernel(ctx context.Context, runtime config.Runtime, head config.HeadConfig) error {
	before, err := WaitBackupWorker(ctx)
	if err != nil {
		return err
	}
	if before.KernelConfigured == nil || *before.KernelConfigured {
		return nil
	}
	if err := prepareBackupKernel("/etc/neptune", runtime, nil, backupKernelPreparation{head: &head}); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "systemctl", "restart", newBackupUnit).Run(); err != nil {
		return fmt.Errorf("restart the configured backup worker: %w", err)
	}
	after, err := WaitBackupWorker(ctx)
	if err != nil {
		return err
	}
	if after.ClientID != before.ClientID || after.KernelConfigured == nil || !*after.KernelConfigured {
		return errors.New("the backup worker did not become ready with the original client identity")
	}
	return nil
}

func unsetBackupOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), "kernel.example.com")
}

func (a backupAdoption) liveKernelEnvironment(ctx context.Context, unit string) (map[string]string, error) {
	pidValue, err := a.unit(ctx, "show", "--value", "--property=MainPID", unit)
	if err != nil {
		return nil, fmt.Errorf("read the running backup worker PID: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(pidValue))
	if err != nil || pid < 2 {
		return nil, errors.New("the running backup worker PID is unavailable")
	}
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil, fmt.Errorf("read the running backup worker environment: %w", err)
	}
	values := map[string]string{}
	for _, entry := range strings.Split(string(body), "\x00") {
		key, value, _ := strings.Cut(entry, "=")
		if key == backupKernelOriginKey || key == backupKernelTokenKey {
			values[key] = value
		}
	}
	return values, nil
}
