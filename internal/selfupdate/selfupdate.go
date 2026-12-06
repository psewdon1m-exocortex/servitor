package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"servitor/internal/api"
	"servitor/internal/config"
	"servitor/internal/hostrelease"
	"servitor/internal/release"
	"servitor/internal/releaseauth"
)

type manifest struct {
	SchemaVersion int    `json:"schema_version"`
	Service       string `json:"service"`
	Version       string `json:"version"`
	Binary        struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	} `json:"binary"`
	Installer struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	} `json:"installer"`
}

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

var versionPattern = regexp.MustCompile(`^updater-v([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)$`)

func Run(runtime config.Runtime, headID string) error { return RunVersion(runtime, headID, "") }

func RunVersion(runtime config.Runtime, headID, requestedVersion string) error {
	source, err := hostrelease.Resolve(runtime, "servitor")
	if err != nil {
		return err
	}
	return applyVersion(runtime, source.Repository, config.HeadConfig{}, requestedVersion)
}

func apply(runtime config.Runtime, repositoryURL string, head config.HeadConfig) error {
	return applyVersion(runtime, repositoryURL, head, "")
}

func applyVersion(runtime config.Runtime, repositoryURL string, head config.HeadConfig, requestedVersion string) error {
	parsed, err := url.Parse(repositoryURL)
	if err != nil || parsed.Scheme != "https" || strings.ToLower(parsed.Hostname()) != "github.com" {
		return errors.New("the Servitor release source must identify an HTTPS GitHub repository")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 2 {
		return errors.New("the Servitor release source must identify owner and repository")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(runtime.CommandTimeoutSec)*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 30 * time.Second}
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=100", parts[0], strings.TrimSuffix(parts[1], ".git"))
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "updater-self-update")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub releases returned HTTP %d", response.StatusCode)
	}
	var releases []githubRelease
	if err := json.NewDecoder(io.LimitReader(response.Body, 4*1024*1024)).Decode(&releases); err != nil {
		return err
	}
	selected := selectRelease(releases, requestedVersion)
	if selected == nil {
		return errors.New("no updater-v* release is available")
	}
	asset := func(name string) string {
		for _, item := range selected.Assets {
			if item.Name == name {
				return item.BrowserDownloadURL
			}
		}
		return ""
	}
	manifestURL := asset("updater-release.json")
	if manifestURL == "" {
		return errors.New("updater release manifest is missing")
	}
	staging := filepath.Join(runtime.StateDir, "self-update")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	manifestPath := filepath.Join(staging, "updater-release.json")
	if err := download(ctx, client, manifestURL, manifestPath, 2*1024*1024); err != nil {
		return err
	}
	var release manifest
	body, err := os.ReadFile(manifestPath)
	if err := releaseauth.VerifyDownloaded(ctx, client, manifestPath, asset("updater-release.json.sig.json"), "updater"); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, &release); err != nil {
		return err
	}
	expectedVersion := versionPattern.FindStringSubmatch(selected.TagName)[1]
	if release.SchemaVersion != 1 || release.Service != "updater" || release.Version != expectedVersion {
		return errors.New("updater release manifest identity mismatch")
	}
	if !supportsUpgrade(release.Version, runtime.UpdaterVersion) {
		return errors.New("refusing an Updater downgrade")
	}
	binaryPath := filepath.Join(staging, "updater.new")
	if err := download(ctx, client, release.Binary.URL, binaryPath, 64*1024*1024); err != nil {
		return err
	}
	if err := verify(binaryPath, release.Binary.SHA256); err != nil {
		return err
	}
	installerArchive := filepath.Join(staging, "installer.tar.gz")
	if err := download(ctx, client, release.Installer.URL, installerArchive, 80*1024*1024); err != nil {
		return err
	}
	if err := verify(installerArchive, release.Installer.SHA256); err != nil {
		return err
	}
	installerRoot, err := extractInstallation(installerArchive, filepath.Join(staging, "installer"), release.Binary.SHA256)
	if err != nil {
		return err
	}
	if release.Version == runtime.UpdaterVersion {
		matches, err := unitMatchesRelease("/etc/systemd/system/updater.service", filepath.Join(installerRoot, "systemd", "updater.service"))
		if err != nil {
			return err
		}
		if matches {
			return nil
		}
	}
	if err := os.Chmod(binaryPath, 0755); err != nil {
		return err
	}
	if output, err := exec.CommandContext(ctx, binaryPath, "version").Output(); err != nil || strings.TrimSpace(string(output)) != release.Version {
		return errors.New("signed Updater binary version does not match its manifest")
	}
	if runtime.DryRun {
		return nil
	}
	restoreUnit, err := prepareHost(ctx, installerRoot, head)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = restoreUnit()
		}
	}()
	executable := "/usr/local/lib/updater/updater"
	previous := executable + ".previous"
	if err := copyFile(executable, previous, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(binaryPath, 0o755); err != nil {
		return err
	}
	candidate := executable + ".new"
	if err := copyFile(binaryPath, candidate, 0o755); err != nil {
		return err
	}
	defer os.Remove(candidate)
	if err := os.Rename(candidate, executable); err != nil {
		return err
	}
	rollback := func() error {
		return errors.Join(os.Rename(previous, executable), restoreUnit(), exec.Command("systemctl", "restart", "updater.service").Run())
	}
	if output, err := exec.CommandContext(ctx, "systemctl", "restart", "updater.service").CombinedOutput(); err != nil {
		return errors.Join(fmt.Errorf("updater restart failed: %s", strings.TrimSpace(string(output))), rollback())
	}
	for attempt := 0; attempt < 20; attempt++ {
		var status map[string]interface{}
		if api.Request(runtime.SocketPath, http.MethodGet, "/v1/health", nil, &status) == nil && status["version"] == release.Version {
			_ = os.Remove(previous)
			committed = true
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.Join(errors.New("updated Updater did not become healthy; restoring previous binary and unit"), rollback())
}

func supportsUpgrade(candidate, current string) bool {
	return release.SupportsMinimum(candidate, current)
}

func download(ctx context.Context, client *http.Client, rawURL, path string, maximum int64) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return errors.New("release asset URL must use HTTPS")
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	request.Header.Set("User-Agent", "updater-self-update")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("release asset returned HTTP %d", response.StatusCode)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	written, err := io.Copy(file, io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return err
	}
	if written > maximum {
		return errors.New("release asset exceeds size limit")
	}
	return file.Sync()
}

func verify(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	expected = strings.ToLower(strings.TrimPrefix(expected, "sha256:"))
	if actual != expected {
		return errors.New("updater binary checksum mismatch")
	}
	return nil
}

func copyFile(source, target string, mode os.FileMode) error {
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, body, mode)
}

func selectRelease(releases []githubRelease, requestedVersion string) *githubRelease {
	var selected *githubRelease
	for index := range releases {
		item := &releases[index]
		version := strings.TrimPrefix(item.TagName, "updater-v")
		if item.Draft || item.Prerelease || !strings.HasPrefix(item.TagName, "updater-v") || !release.Stable(version) || (requestedVersion != "" && version != requestedVersion) {
			continue
		}
		if selected == nil || release.Upgrade(version, strings.TrimPrefix(selected.TagName, "updater-v")) {
			selected = item
		}
	}
	return selected
}
