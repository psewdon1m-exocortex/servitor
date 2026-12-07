package release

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
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"servitor/internal/model"
	"servitor/internal/releaseauth"
)

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?$`)

const maxComposeBundleBytes int64 = 128 * 1024 * 1024

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

type Resolved struct {
	Manifest     model.ReleaseManifest
	ManifestPath string
	ComposePath  string
}

func Resolve(ctx context.Context, repositoryURL, service, requestedVersion, stagingDir string) (Resolved, error) {
	owner, repository, err := repositoryCoordinates(repositoryURL)
	if err != nil {
		return Resolved{}, err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=100", url.PathEscape(owner), url.PathEscape(repository))
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "updater")
	request.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	response, err := client.Do(request)
	if err != nil {
		return Resolved{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Resolved{}, fmt.Errorf("GitHub releases returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4*1024*1024+1))
	if err != nil || len(body) > 4*1024*1024 {
		return Resolved{}, errors.New("GitHub releases response is invalid or too large")
	}
	var releases []githubRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return Resolved{}, err
	}
	candidates := make([]githubRelease, 0)
	for _, item := range releases {
		version, matchesService := versionFromServiceTag(service, item.TagName)
		if item.Draft || item.Prerelease || !matchesService || !Stable(version) {
			continue
		}
		if requestedVersion != "" && version != requestedVersion {
			continue
		}
		candidates = append(candidates, item)
	}
	sort.Slice(candidates, func(i, j int) bool {
		left, _ := versionFromServiceTag(service, candidates[i].TagName)
		right, _ := versionFromServiceTag(service, candidates[j].TagName)
		return compareVersion(left, right) > 0
	})
	if len(candidates) == 0 {
		return Resolved{}, fmt.Errorf("no %s release matches version %q", service, requestedVersion)
	}
	selected := candidates[0]
	assetURL := func(name string) string {
		for _, asset := range selected.Assets {
			if asset.Name == name {
				return asset.BrowserDownloadURL
			}
		}
		return ""
	}
	manifestName := service + "-release.json"
	manifestURL := assetURL(manifestName)
	if manifestURL == "" {
		return Resolved{}, errors.New("release manifest is missing")
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return Resolved{}, err
	}
	manifestPath := filepath.Join(stagingDir, manifestName)
	if err := download(ctx, client, manifestURL, manifestPath, 2*1024*1024); err != nil {
		return Resolved{}, err
	}
	manifestBody, err := os.ReadFile(manifestPath)
	if err := releaseauth.VerifyDownloaded(ctx, client, manifestPath, assetURL(manifestName+".sig.json"), service); err != nil {
		return Resolved{}, err
	}
	if err != nil {
		return Resolved{}, err
	}
	var manifest model.ReleaseManifest
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return Resolved{}, fmt.Errorf("invalid release manifest: %w", err)
	}
	version, _ := versionFromServiceTag(service, selected.TagName)
	if manifest.SchemaVersion != 1 || manifest.Service != service || manifest.Version != version {
		return Resolved{}, errors.New("release manifest identity does not match the selected release")
	}
	if !strings.HasPrefix(manifest.Image.Digest, "sha256:") || manifest.Image.Reference == "" {
		return Resolved{}, errors.New("release manifest image is invalid")
	}
	if !semver.MatchString(manifest.MinimumUpdaterVersion) {
		return Resolved{}, errors.New("release manifest minimum_updater_version is invalid")
	}
	if manifest.DatabaseSchema < 1 {
		return Resolved{}, errors.New("release manifest database_schema is invalid")
	}
	if manifest.RollbackRestore != "" && !((service == "laboratory" && manifest.RollbackRestore == "laboratory-offline-v1") || (service == "saturn" && manifest.RollbackRestore == "saturn-offline-v1")) {
		return Resolved{}, errors.New("release manifest rollback_restore is unsupported")
	}
	if service == "mastermind" {
		if err := ValidateMastermind(manifest); err != nil {
			return Resolved{}, err
		}
	}
	if service == "saturn" && !regexp.MustCompile(`^[a-zA-Z0-9._:/-]+@sha256:[a-f0-9]{64}$`).MatchString(manifest.WebImage) {
		return Resolved{}, errors.New("Saturn web image must be pinned to a digest")
	}
	composePath := filepath.Join(stagingDir, service+"-compose.tar.gz")
	if err := download(ctx, client, manifest.ComposeBundle.URL, composePath, maxComposeBundleBytes); err != nil {
		return Resolved{}, err
	}
	if err := verifySHA256(composePath, manifest.ComposeBundle.SHA256); err != nil {
		return Resolved{}, err
	}
	return Resolved{Manifest: manifest, ManifestPath: manifestPath, ComposePath: composePath}, nil
}

func versionFromServiceTag(service, tag string) (string, bool) {
	if service == "updater" || service == "servitor" {
		return ServitorTagVersion(tag)
	}
	prefix := service + "-v"
	if len(tag) <= len(prefix) || !strings.EqualFold(tag[:len(prefix)], prefix) {
		return "", false
	}
	version := tag[len(prefix):]
	if !semver.MatchString(version) {
		return "", false
	}
	return version, true
}

func repositoryCoordinates(raw string) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || strings.ToLower(parsed.Hostname()) != "github.com" {
		return "", "", errors.New("repository must be an HTTPS GitHub URL")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 2 {
		return "", "", errors.New("repository URL must identify owner and repository")
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), nil
}

func download(ctx context.Context, client *http.Client, rawURL, path string, maximum int64) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return errors.New("release asset URL must use HTTPS")
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	request.Header.Set("User-Agent", "updater")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("release asset returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maximum {
		return fmt.Errorf(
			"release asset %q exceeds the configured %d MiB size limit",
			filepath.Base(path),
			maximum/(1024*1024),
		)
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
		return fmt.Errorf(
			"release asset %q exceeds the configured %d MiB size limit",
			filepath.Base(path),
			maximum/(1024*1024),
		)
	}
	return file.Sync()
}

func verifySHA256(path, expected string) error {
	expected = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(expected), "sha256:"))
	if len(expected) != 64 {
		return errors.New("expected SHA-256 is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("release asset checksum mismatch")
	}
	return nil
}

func compareVersion(left, right string) int {
	a, b := semver.FindStringSubmatch(left), semver.FindStringSubmatch(right)
	for index := 1; index <= 3; index++ {
		av, _ := strconv.Atoi(a[index])
		bv, _ := strconv.Atoi(b[index])
		if av > bv {
			return 1
		}
		if av < bv {
			return -1
		}
	}
	if a[4] == b[4] {
		return 0
	}
	if a[4] == "" {
		return 1
	}
	if b[4] == "" {
		return -1
	}
	return strings.Compare(a[4], b[4])
}

func SupportsMinimum(current, minimum string) bool {
	if minimum == "" {
		return true
	}
	if !semver.MatchString(current) || !semver.MatchString(minimum) {
		return false
	}
	return compareVersion(current, minimum) >= 0
}
