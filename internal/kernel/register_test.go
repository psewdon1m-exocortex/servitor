package kernel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadLiveDistinguishesUnavailableKernelFromRejectedCredentials(t *testing.T) {
	status := http.StatusServiceUnavailable
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	defer server.Close()
	cache := filepath.Join(t.TempDir(), "register.json")
	if _, err := LoadLive(server.URL, "machine-token", cache, time.Second, "repositories.updater.url"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("503 must allow the host fallback: %v", err)
	}
	status = http.StatusUnauthorized
	if _, err := LoadLive(server.URL, "machine-token", cache, time.Second, "repositories.updater.url"); err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("401 must not allow the host fallback: %v", err)
	}
}

func TestLoadLiveSelectsServitorRepositoryBeforeLegacyReference(t *testing.T) {
	const ref = "volt://3518462b-bb66-459a-a1ab-c38a837740ab/4"
	const repository = "https://github.com/example/servitor"
	const credential = "same-scoped-machine-token"
	for _, test := range []struct {
		name           string
		canonical      bool
		legacy         bool
		denyResolution bool
		wantKey        string
	}{
		{name: "legacy only", legacy: true, wantKey: legacyUpdaterRepositoryKey},
		{name: "canonical only", canonical: true, wantKey: ServitorRepositoryKey},
		{name: "both", canonical: true, legacy: true, wantKey: ServitorRepositoryKey},
		{name: "canonical denied", canonical: true, legacy: true, denyResolution: true, wantKey: ServitorRepositoryKey},
	} {
		t.Run(test.name, func(t *testing.T) {
			repositories := map[string]any{}
			if test.canonical {
				repositories["servitor"] = map[string]string{"url": ref}
			}
			if test.legacy {
				repositories["updater"] = map[string]string{"url": ref}
			}
			values := map[string]any{"repositories": repositories}
			encoded, _ := json.Marshal(map[string]any{"values": values})
			checksum := sha256.Sum256(encoded)
			requests := make(chan []string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+credential {
					t.Error("Kernel request did not use the existing scoped credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Method == http.MethodGet {
					json.NewEncoder(w).Encode(Snapshot{Schema: "exocortex.register.snapshot.v1", Revision: "r1", Checksum: "sha256:" + hex.EncodeToString(checksum[:]), Values: values})
					return
				}
				var payload struct{ Keys []string }
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests <- payload.Keys
				if test.denyResolution {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{
					"schema": "exocortex.register.resolution.v1",
					"values": map[string]any{test.wantKey: map[string]string{"value": repository}},
				})
			}))
			defer server.Close()

			snapshot, err := LoadLive(server.URL, credential, filepath.Join(t.TempDir(), "register.json"), time.Second, ServitorRepositoryKey)
			if test.denyResolution {
				var denied ResolutionStatusError
				if !errors.As(err, &denied) || denied.StatusCode != http.StatusForbidden {
					t.Fatalf("expected canonical denial to stop resolution, got %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				got, err := String(snapshot, ServitorRepositoryKey)
				if err != nil || got != repository {
					t.Fatalf("canonical source = %q, %v", got, err)
				}
			}
			if len(requests) != 1 {
				t.Fatalf("expected one scoped resolution, got %d", len(requests))
			}
			keys := <-requests
			if len(keys) != 1 || keys[0] != test.wantKey {
				t.Fatalf("resolved %v, want [%s]", keys, test.wantKey)
			}
		})
	}
}

func TestLoadResolvesOnlyUpdaterMetadataWithLargeRegister(t *testing.T) {
	ref := "volt://3518462b-bb66-459a-a1ab-c38a837740ab/4"
	private := map[string]interface{}{}
	for i := 0; i < 100; i++ {
		private[fmt.Sprintf("secret%d", i)] = ref
	}
	values := map[string]interface{}{"credentials": private, "repositories": map[string]interface{}{"laboratory": map[string]interface{}{"url": ref}, "wyvern": map[string]interface{}{"url": ref}}}
	raw, _ := json.Marshal(map[string]interface{}{"values": values})
	sum := sha256.Sum256(raw)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/register/snapshot" {
			json.NewEncoder(w).Encode(Snapshot{Schema: "exocortex.register.snapshot.v1", Revision: "scope-1", Checksum: "sha256:" + hex.EncodeToString(sum[:]), Values: values})
			return
		}
		calls++
		var payload struct {
			Keys []string `json:"keys"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if len(payload.Keys) != 2 || payload.Keys[0] != "repositories.laboratory.url" || payload.Keys[1] != "repositories.wyvern.url" {
			t.Errorf("unexpected secret resolution: %v", payload.Keys)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"schema": "exocortex.register.resolution.v1", "values": map[string]interface{}{"repositories.laboratory.url": map[string]string{"value": "https://github.com/synthetic/laboratory"}, "repositories.wyvern.url": map[string]string{"value": "https://github.com/synthetic/wyvern"}}})
	}))
	defer server.Close()
	cache := filepath.Join(t.TempDir(), "register.json")
	for i := 0; i < 2; i++ {
		snapshot, err := Load(server.URL, "audit-token", cache, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := snapshot.Values["credentials"]; ok {
			t.Fatal("unrequested credentials returned")
		}
		if _, err := String(snapshot, "repositories.laboratory.url"); err != nil {
			t.Fatal(err)
		}
		if value, err := String(snapshot, "repositories.wyvern.url"); err != nil || value != "https://github.com/synthetic/wyvern" {
			t.Fatalf("Wyvern repository was not resolved: %q, %v", value, err)
		}
	}
	if calls != 2 {
		t.Fatalf("wanted one resolve per load, got %d", calls)
	}
	bytes, _ := os.ReadFile(cache)
	if strings.Contains(string(bytes), "https://github.com/synthetic") {
		t.Fatal("resolved value persisted")
	}
}

func TestLoadNeverForwardsCredentialsOnRedirect(t *testing.T) {
	for _, endpoint := range []string{"snapshot", "resolve"} {
		t.Run(endpoint, func(t *testing.T) {
			leaks := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaks++; w.WriteHeader(200) }))
			defer target.Close()
			ref := "volt://3518462b-bb66-459a-a1ab-c38a837740ab/4"
			values := map[string]interface{}{"services": map[string]interface{}{"saturn": map[string]interface{}{"sni": ref}}}
			raw, _ := json.Marshal(map[string]interface{}{"values": values})
			sum := sha256.Sum256(raw)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/"+endpoint) {
					http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
					return
				}
				json.NewEncoder(w).Encode(Snapshot{Schema: "exocortex.register.snapshot.v1", Revision: "redirect-1", Checksum: "sha256:" + hex.EncodeToString(sum[:]), Values: values})
			}))
			defer server.Close()
			if _, err := Load(server.URL, "audit-token", filepath.Join(t.TempDir(), "register.json"), time.Second); err == nil {
				t.Fatal("redirect accepted")
			}
			if leaks != 0 {
				t.Fatalf("redirect destination contacted %d times", leaks)
			}
		})
	}
}

func TestNumericReferencesResolveThroughKernelAndOnlyReferencesAreCached(t *testing.T) {
	ref := "volt://3518462b-bb66-459a-a1ab-c38a837740ab/4"
	values := map[string]interface{}{"services": map[string]interface{}{"saturn": map[string]interface{}{"sni": ref}}}
	raw, _ := json.Marshal(map[string]interface{}{"values": values})
	sum := sha256.Sum256(raw)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer audit-only-token" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v1/register/snapshot":
			json.NewEncoder(w).Encode(Snapshot{Schema: "exocortex.register.snapshot.v1", Revision: "audit-1", Checksum: "sha256:" + hex.EncodeToString(sum[:]), Values: values})
		case "/api/v1/register/resolve":
			calls++
			json.NewEncoder(w).Encode(map[string]interface{}{"schema": "exocortex.register.resolution.v1", "values": map[string]interface{}{"services.saturn.sni": map[string]string{"value": "saturn-audit-canary.invalid"}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cache := filepath.Join(t.TempDir(), "register.json")
	snapshot, err := Load(server.URL, "audit-only-token", cache, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	value, err := String(snapshot, "services.saturn.sni")
	if err != nil || value != "saturn-audit-canary.invalid" || calls != 1 {
		t.Fatalf("resolution failed: %v, calls %d", err, calls)
	}
	bytes, err := os.ReadFile(cache)
	if err != nil || strings.Contains(string(bytes), "saturn-audit-canary") || !strings.Contains(string(bytes), ref) {
		t.Fatal("cache must contain references only")
	}
}

func TestReferenceContractRejectsInvalidPositions(t *testing.T) {
	for _, suffix := range []string{"0", "6", "04", "-1", "3518462b-bb66-459a-a1ab-c38a837740ab"} {
		if voltReference.MatchString("volt://3518462b-bb66-459a-a1ab-c38a837740ab/" + suffix) {
			t.Fatalf("accepted invalid position %s", suffix)
		}
	}
	if !voltReference.MatchString("volt://019926ad-1034-7000-8000-c38a837740ab/5") {
		t.Fatal("UUID v7 position contract rejected")
	}
}
