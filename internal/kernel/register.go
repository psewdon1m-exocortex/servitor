package kernel

import (
	"bytes"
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
	"strings"
	"time"
)

var voltReference = regexp.MustCompile(`(?i)^volt://[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-5]$`)
var ErrUnavailable = errors.New("Kernel connection unavailable")

const ServitorRepositoryKey = "repositories.servitor.url"
const legacyUpdaterRepositoryKey = "repositories.updater.url"

type ResolutionStatusError struct{ StatusCode int }

func (e ResolutionStatusError) Error() string {
	return fmt.Sprintf("Kernel value resolution returned HTTP %d", e.StatusCode)
}

type Snapshot struct {
	Schema   string                 `json:"schema"`
	Revision string                 `json:"revision"`
	Checksum string                 `json:"checksum"`
	Values   map[string]interface{} `json:"values"`
}

func Load(kernelURL, token, cachePath string, timeout time.Duration) (Snapshot, error) {
	return load(kernelURL, token, cachePath, timeout, true, nil)
}

// LoadLive accepts a 304 from a reachable Kernel but never treats a cached
// snapshot as authority when the connection fails.
func LoadLive(kernelURL, token, cachePath string, timeout time.Duration, wanted ...string) (Snapshot, error) {
	return load(kernelURL, token, cachePath, timeout, false, wanted)
}

func load(kernelURL, token, cachePath string, timeout time.Duration, offlineCache bool, wanted []string) (Snapshot, error) {
	var cached Snapshot
	cacheValid := false
	if body, err := os.ReadFile(cachePath); err == nil && json.Unmarshal(body, &cached) == nil && verify(cached) == nil {
		cacheValid = true
	}
	parsed, err := url.Parse(kernelURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return Snapshot{}, errors.New("KERNEL_URL must be a valid HTTP or HTTPS URL")
	}
	req, _ := http.NewRequest(http.MethodGet, strings.TrimRight(kernelURL, "/")+"/api/v1/register/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.exocortex.register+json; version=1")
	if cacheValid {
		req.Header.Set("If-None-Match", `"`+cached.Revision+`"`)
	}
	client := &http.Client{Timeout: timeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, remoteErr := client.Do(req)
	if remoteErr != nil && !offlineCache {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrUnavailable, remoteErr)
	}
	if remoteErr == nil {
		defer response.Body.Close()
		if response.StatusCode == http.StatusNotModified && cacheValid {
			return resolveSnapshot(kernelURL, token, cached, client, wanted)
		}
		if response.StatusCode == http.StatusOK {
			body, err := io.ReadAll(io.LimitReader(response.Body, 3*1024*1024+1))
			if err == nil && len(body) <= 3*1024*1024 {
				var snapshot Snapshot
				if json.Unmarshal(body, &snapshot) == nil && verify(snapshot) == nil {
					_ = os.MkdirAll(filepath.Dir(cachePath), 0o700)
					_ = os.WriteFile(cachePath+".tmp", body, 0o600)
					_ = os.Rename(cachePath+".tmp", cachePath)
					return resolveSnapshot(kernelURL, token, snapshot, client, wanted)
				}
			}
		}
		remoteErr = fmt.Errorf("Kernel Register returned HTTP %d", response.StatusCode)
		if !offlineCache && response.StatusCode >= 500 {
			return Snapshot{}, fmt.Errorf("%w: %v", ErrUnavailable, remoteErr)
		}
	}
	if cacheValid && offlineCache {
		return resolveSnapshot(kernelURL, token, cached, client, wanted)
	}
	return Snapshot{}, fmt.Errorf("Kernel unavailable and no last-known-good Register exists: %w", remoteErr)
}

type resolutionResponse struct {
	Schema string `json:"schema"`
	Values map[string]struct {
		Value string `json:"value"`
	} `json:"values"`
}

func collectReferences(value interface{}, prefix string, output map[string]string) error {
	switch current := value.(type) {
	case map[string]interface{}:
		for key, child := range current {
			next := key
			if prefix != "" {
				next = prefix + "." + key
			}
			if err := collectReferences(child, next, output); err != nil {
				return err
			}
		}
	case string:
		if !voltReference.MatchString(current) {
			return fmt.Errorf("Register key %s is not mapped to Volt", prefix)
		}
		output[prefix] = current
	default:
		return fmt.Errorf("Register key %s is not a string reference", prefix)
	}
	return nil
}

func setDotted(values map[string]interface{}, key, value string) {
	parts := strings.Split(key, ".")
	current := values
	for _, part := range parts[:len(parts)-1] {
		if current[part] == nil {
			current[part] = map[string]interface{}{}
		}
		current = current[part].(map[string]interface{})
	}
	current[parts[len(parts)-1]] = value
}

func resolveSnapshot(kernelURL, token string, snapshot Snapshot, client *http.Client, wanted []string) (Snapshot, error) {
	references := map[string]string{}
	if err := collectReferences(snapshot.Values, "", references); err != nil {
		return Snapshot{}, err
	}
	keys := make([]string, 0, len(references))
	selected := map[string]bool{}
	for _, key := range wanted {
		selected[key] = true
	}
	legacyExplicitlyRequested := selected[legacyUpdaterRepositoryKey]
	_, hasServitorReference := references[ServitorRepositoryKey]
	useLegacyServitorReference := selected[ServitorRepositoryKey] && !hasServitorReference
	if useLegacyServitorReference {
		selected[legacyUpdaterRepositoryKey] = true
	}
	for key := range references {
		if len(wanted) > 0 && selected[key] || len(wanted) == 0 && updaterMetadataKey(key) {
			keys = append(keys, key)
		}
	}
	snapshot.Values = map[string]interface{}{}
	sort.Strings(keys)
	for start := 0; start < len(keys); start += 20 {
		end := start + 20
		if end > len(keys) {
			end = len(keys)
		}
		body, _ := json.Marshal(map[string]interface{}{"keys": keys[start:end]})
		req, _ := http.NewRequest(http.MethodPost, strings.TrimRight(kernelURL, "/")+"/api/v1/register/resolve", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			return Snapshot{}, fmt.Errorf("%w: Kernel value resolution failed: %v", ErrUnavailable, err)
		}
		payload, readErr := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
		response.Body.Close()
		if readErr != nil || len(payload) > 1024*1024 || response.StatusCode != http.StatusOK {
			return Snapshot{}, ResolutionStatusError{StatusCode: response.StatusCode}
		}
		var resolved resolutionResponse
		if json.Unmarshal(payload, &resolved) != nil || resolved.Schema != "exocortex.register.resolution.v1" {
			return Snapshot{}, errors.New("invalid Kernel value resolution response")
		}
		for _, key := range keys[start:end] {
			item, ok := resolved.Values[key]
			if !ok {
				return Snapshot{}, fmt.Errorf("Kernel omitted Register key %s", key)
			}
			if useLegacyServitorReference && key == legacyUpdaterRepositoryKey {
				setDotted(snapshot.Values, ServitorRepositoryKey, item.Value)
				if !legacyExplicitlyRequested {
					continue
				}
			}
			setDotted(snapshot.Values, key, item.Value)
		}
	}
	return snapshot, nil
}

// Updater consumes release locations and Saturn enrollment coordinates only.
// Never resolve application credentials merely because a head was added to Register.
func updaterMetadataKey(key string) bool {
	if key == "services.saturn.sni" || key == "services.saturn.port" {
		return true
	}
	for _, service := range []string{"kernel", "volt", "saturn", "chronos", "laboratory", "neptune", "gryphon", "wyvern", "updater", "mastermind"} {
		if key == "repositories."+service+".url" {
			return true
		}
	}
	return false
}

func verify(snapshot Snapshot) error {
	if snapshot.Schema != "exocortex.register.snapshot.v1" || snapshot.Revision == "" || snapshot.Values == nil {
		return errors.New("invalid Kernel Register snapshot")
	}
	body, _ := json.Marshal(map[string]interface{}{"values": snapshot.Values})
	sum := sha256.Sum256(body)
	expected := "sha256:" + hex.EncodeToString(sum[:])
	if snapshot.Checksum != expected {
		return errors.New("Kernel Register checksum mismatch")
	}
	return nil
}

func String(snapshot Snapshot, key string) (string, error) {
	var current interface{} = snapshot.Values
	for _, part := range strings.Split(key, ".") {
		object, ok := current.(map[string]interface{})
		if !ok {
			return "", fmt.Errorf("Register key %s is unavailable", key)
		}
		current, ok = object[part]
		if !ok {
			return "", fmt.Errorf("Register key %s is unavailable", key)
		}
	}
	value, ok := current.(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("Register key %s is invalid", key)
	}
	return strings.TrimSpace(value), nil
}
