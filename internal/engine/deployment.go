package engine

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"servitor/internal/config"
)

type deploymentFile struct {
	Name                string   `json:"name"`
	Existed             bool     `json:"existed"`
	Data                []byte   `json:"data,omitempty"`
	EnvironmentMetadata bool     `json:"environment_metadata,omitempty"`
	AddedKeys           []string `json:"added_keys,omitempty"`
	TrailingNewlines    string   `json:"trailing_newlines,omitempty"`
}

// Only versioned files under the registered application directory are applied.
// Installed host agents/trust, operator environment and data are not replaced.
func deploymentNames(service string) map[string]bool {
	// The host ingress is operator-owned. In particular, Saturn is published
	// through the server's Nginx configuration, so application releases must
	// neither require nor overwrite an embedded reverse-proxy configuration.
	return map[string]bool{"compose.production.yaml": true}
}

// A Mastermind group carries its own operator documentation and verification
// tools. Host helper binaries, trust and operator inputs stay outside Apply.
func allowedDeploymentName(service, name string) bool {
	if deploymentNames(service)[name] {
		return true
	}
	if service != "mastermind" || path.Clean(name) != name || strings.ContainsAny(name, "\\\x00:") || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") {
		return false
	}
	for _, prefix := range []string{"docs/", "integrations/patches/"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	switch name {
	case "README.md", "requirements.md", "pyproject.toml", "requirements.lock", "requirements.worker.lock", "embedding-model.lock.json",
		"mastermind-release.json", "mastermind-release.json.sig.json", "packaging/install.py", "packaging/release_verify.py",
		"vendor/updater/install.sh", "vendor/updater/updater-linux-amd64", "vendor/updater/systemd/updater.service",
		"vendor/updater/release-trust/updater.pem", "vendor/updater/release-trust/neptune.pem", "vendor/updater/release-trust/gryphon.pem",
		"packaging/nginx/mastermind-http.conf", "packaging/nginx/mastermind-proxy.conf", "packaging/nginx/mastermind-server.conf.template":
		return true
	}
	return false
}

func deploymentFileLimit(name string) int64 {
	if name == "vendor/updater/updater-linux-amd64" {
		return 32 * 1024 * 1024
	}
	return 1024 * 1024
}

func readDeployment(bundle, service string) (map[string][]byte, error) {
	if bundle == "" {
		return nil, errors.New("verified deployment bundle is missing")
	}
	wanted, result, seen := deploymentNames(service), map[string][]byte{}, map[string]bool{}
	var total int64
	accept := func(name string, size int64, regular bool, r io.Reader) error {
		name = strings.TrimPrefix(name, "./")
		if name == "" || name == "." {
			return nil
		}
		if strings.ContainsAny(name, "\\\x00:") || strings.HasPrefix(name, "/") || path.Clean(name) != strings.TrimSuffix(name, "/") || size < 0 {
			return errors.New("invalid deployment bundle member")
		}
		total += size
		if total > 256*1024*1024 || len(seen) >= 10000 || seen[name] {
			return errors.New("deployment bundle limits or duplicate member")
		}
		seen[name] = true
		if !regular {
			if strings.HasSuffix(name, "/") {
				return nil
			}
			return errors.New("deployment bundle links and special files are forbidden")
		}
		if !allowedDeploymentName(service, name) && !((service == "chronos" || service == "laboratory") && name == ".env.example") {
			return nil
		}
		if size > deploymentFileLimit(name) {
			return errors.New("deployment configuration exceeds limit")
		}
		data, err := io.ReadAll(io.LimitReader(r, deploymentFileLimit(name)+1))
		if err != nil {
			return err
		}
		if int64(len(data)) != size {
			return errors.New("deployment member length mismatch")
		}
		result[name] = data
		return nil
	}
	if service == "saturn" {
		archive, err := zip.OpenReader(bundle)
		if err != nil {
			return nil, err
		}
		defer archive.Close()
		for _, entry := range archive.File {
			if entry.UncompressedSize64 > 256*1024*1024 {
				return nil, errors.New("deployment member exceeds limit")
			}
			stream, err := entry.Open()
			if err != nil {
				return nil, err
			}
			err = accept(entry.Name, int64(entry.UncompressedSize64), entry.Mode().IsRegular(), stream)
			stream.Close()
			if err != nil {
				return nil, err
			}
		}
	} else {
		file, err := os.Open(bundle)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		compressed, err := gzip.NewReader(file)
		if err != nil {
			return nil, err
		}
		defer compressed.Close()
		reader := tar.NewReader(compressed)
		for {
			h, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			if err = accept(h.Name, h.Size, h.Typeflag == tar.TypeReg, reader); err != nil {
				return nil, err
			}
		}
	}
	for name := range wanted {
		if len(result[name]) == 0 {
			return nil, errors.New("required deployment configuration is missing: " + name)
		}
	}
	return result, nil
}

func deploymentTarget(head config.HeadConfig, name string) (string, error) {
	managedEnvironment := (head.Service == "chronos" || head.Service == "laboratory") && name == ".env"
	if !allowedDeploymentName(head.Service, name) && !managedEnvironment {
		return "", errors.New("invalid deployment target")
	}
	target := filepath.Join(head.ProjectDir, filepath.FromSlash(name))
	if managedEnvironment {
		target = head.EnvFile
	}
	if name == "compose.production.yaml" {
		target = filepath.Join(head.ProjectDir, head.ComposeFile)
	}
	rel, err := filepath.Rel(head.ProjectDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("deployment target escapes project")
	}
	current := head.ProjectDir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("deployment target is a symbolic link")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return target, nil
}

func atomicDeploymentWrite(filename string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0750); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(filename), ".updater-deployment-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), filename); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(filename))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func snapshotDeployment(head config.HeadConfig, files map[string][]byte, snapshot string) error {
	previous := []deploymentFile{}
	for name := range files {
		target, err := deploymentTarget(head, name)
		if err != nil {
			return err
		}
		info, err := os.Stat(target)
		if errors.Is(err, os.ErrNotExist) {
			previous = append(previous, deploymentFile{Name: name})
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > deploymentFileLimit(name) {
			return errors.New("existing deployment file is invalid")
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		if name == ".env" {
			keys := map[string]bool{}
			for _, line := range strings.Split(string(data), "\n") {
				if key, _, ok := strings.Cut(line, "="); ok {
					keys[strings.TrimSpace(key)] = true
				}
			}
			added := []string{}
			for _, line := range strings.Split(string(files[name]), "\n") {
				if key, _, ok := strings.Cut(line, "="); ok && !keys[strings.TrimSpace(key)] {
					added = append(added, strings.TrimSpace(key))
				}
			}
			tail := string(data[len(strings.TrimRight(string(data), "\r\n")):])
			previous = append(previous, deploymentFile{Name: name, Existed: true, EnvironmentMetadata: true, AddedKeys: added, TrailingNewlines: tail})
		} else {
			previous = append(previous, deploymentFile{Name: name, Existed: true, Data: data})
		}
	}
	body, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	return atomicDeploymentWrite(snapshot, body)
}

func applyDeployment(head config.HeadConfig, files map[string][]byte) error {
	for name, data := range files {
		target, err := deploymentTarget(head, name)
		if err != nil {
			return err
		}
		if err = atomicDeploymentWrite(target, data); err != nil {
			return err
		}
	}
	return nil
}

// Check the same directories used by atomic deployment and environment writes
// before recording that host mutation has begun. A stale systemd ReadWritePaths
// then fails without attempting rollback through the same read-only directory.
func preflightDeploymentWritable(head config.HeadConfig, files map[string][]byte) error {
	directories := map[string]bool{filepath.Dir(head.EnvFile): true}
	for name := range files {
		target, err := deploymentTarget(head, name)
		if err != nil {
			return err
		}
		directories[filepath.Dir(target)] = true
	}
	for directory := range directories {
		probe, err := os.CreateTemp(directory, ".updater-preflight-")
		if err != nil {
			return fmt.Errorf("deployment directory %s is not writable: %w", directory, err)
		}
		name := probe.Name()
		if err := probe.Close(); err != nil {
			_ = os.Remove(name)
			return err
		}
		if err := os.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

func restoreDeployment(head config.HeadConfig, snapshot string) error {
	if snapshot == "" {
		return nil
	} // Older jobs did not replace deployment files.
	info, err := os.Stat(snapshot)
	if err != nil {
		return err
	}
	if info.Size() > 64*1024*1024 {
		return errors.New("deployment snapshot exceeds limit")
	}
	body, err := os.ReadFile(snapshot)
	if err != nil {
		return err
	}
	var files []deploymentFile
	if err = json.Unmarshal(body, &files); err != nil {
		return err
	}
	// Updater releases through 0.4.7 included Saturn's retired Caddyfile in
	// rollback snapshots. Keep those snapshots usable for Compose rollback, but
	// deliberately leave the operator-owned server ingress untouched.
	if head.Service == "saturn" {
		filtered := make([]deploymentFile, 0, len(files))
		seen := map[string]bool{}
		for _, file := range files {
			if seen[file.Name] {
				return errors.New("duplicate deployment snapshot member")
			}
			seen[file.Name] = true
			if file.Name != "infra/production/Caddyfile" {
				filtered = append(filtered, file)
			}
		}
		files = filtered
	}
	additionalEnvironment := (head.Service == "chronos" || head.Service == "laboratory") && len(files) == len(deploymentNames(head.Service))+1
	mastermindMetadata := head.Service == "mastermind" && len(files) >= 1 && len(files) <= 256
	if len(files) != len(deploymentNames(head.Service)) && !additionalEnvironment && !mastermindMetadata {
		return errors.New("deployment snapshot is incomplete")
	}
	seen := map[string]bool{}
	targets := map[string]string{}
	for _, file := range files {
		target, err := deploymentTarget(head, file.Name)
		if err != nil {
			return err
		}
		if seen[file.Name] {
			return errors.New("duplicate deployment snapshot member")
		}
		seen[file.Name] = true
		if int64(len(file.Data)) > deploymentFileLimit(file.Name) || !file.Existed && len(file.Data) != 0 {
			return errors.New("invalid deployment snapshot file contents")
		}
		targets[file.Name] = target
	}
	for required := range deploymentNames(head.Service) {
		if !seen[required] {
			return errors.New("deployment snapshot omits required configuration")
		}
	}
	// Validate the whole snapshot before changing the first deployment file.
	for _, file := range files {
		target := targets[file.Name]
		if file.Name == ".env" && file.EnvironmentMetadata {
			current, readErr := os.ReadFile(target)
			if readErr != nil {
				return readErr
			}
			added := map[string]bool{}
			for _, key := range file.AddedKeys {
				added[key] = true
			}
			lines := []string{}
			for _, line := range strings.Split(string(current), "\n") {
				key, _, _ := strings.Cut(line, "=")
				if !added[strings.TrimSpace(key)] {
					lines = append(lines, line)
				}
			}
			err = atomicDeploymentWrite(target, []byte(strings.TrimRight(strings.Join(lines, "\n"), "\r\n")+file.TrailingNewlines))
		} else if file.Existed {
			err = atomicDeploymentWrite(target, file.Data)
		} else {
			err = os.Remove(target)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// The signed template supplies missing safe defaults. Existing operator values,
// credentials and comments remain byte-for-byte. Rollback records only names
// of newly added defaults, never a second copy of environment secrets.
func prepareHeadEnvironment(head config.HeadConfig, files map[string][]byte) error {
	template, present := files[".env.example"]
	if !present {
		return nil
	}
	delete(files, ".env.example")
	if head.Service != "chronos" && head.Service != "laboratory" {
		return errors.New("unexpected environment migration")
	}
	original, err := os.ReadFile(head.EnvFile)
	if err != nil {
		return err
	}
	if len(original) > 1024*1024 {
		return errors.New("head environment exceeds limit")
	}
	existing := map[string]bool{}
	for _, line := range strings.Split(string(original), "\n") {
		if k, _, ok := strings.Cut(line, "="); ok {
			existing[strings.TrimSpace(k)] = true
		}
	}
	merged := strings.TrimRight(string(original), "\r\n") + "\n"
	for _, line := range strings.Split(string(template), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || existing[k] {
			continue
		}
		if strings.ContainsAny(k, " \t\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("invalid signed environment default")
		}
		if strings.Contains(v, "CHANGE_ME") || strings.HasPrefix(v, "replace-") || strings.HasPrefix(v, "change-") {
			continue
		}
		merged += k + "=" + v + "\n"
		existing[k] = true
	}
	files[".env"] = []byte(merged)
	return nil
}
