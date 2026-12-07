package release

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

type discoveryTransport func(*http.Request) (*http.Response, error)

func (f discoveryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestServitorDiscoveryUsesBothTagFamilies(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	http.DefaultClient = &http.Client{Transport: discoveryTransport(func(*http.Request) (*http.Response, error) {
		body := `[{"tag_name":"updater-v0.6.25"},{"tag_name":"servitor-v0.6.25"},
			{"tag_name":"updater-v0.6.24"},{"tag_name":"servitor-v0.6.26","prerelease":true}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	got, err := Discover(context.Background(), "https://github.com/example/servitor", "updater", "0.6.24")
	if err != nil || got.Tag != "servitor-v0.6.25" || !got.UpdateAvailable || got.Component != "updater" {
		t.Fatalf("operator discovery did not select the canonical Servitor tag: %+v, %v", got, err)
	}
}

func TestNeptuneDiscoveryRequiresSignedLinuxAssetsForTheHost(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	manifest := "neptune-linux-release-linux-" + strings.Replace(runtime.GOARCH, "amd64", "x64", 1) + ".json"
	body := fmt.Sprintf(`[
		{"tag_name":"neptune-v0.2.5","assets":[{"name":"neptune-windows-release.json","browser_download_url":"https://example.org/windows"}]},
		{"tag_name":"neptune-v0.2.4","assets":[{"name":%q,"browser_download_url":"https://example.org/unsigned"}]},
		{"tag_name":"neptune-v0.2.3","assets":[
			{"name":%q,"browser_download_url":"https://example.org/manifest"},
			{"name":%q,"browser_download_url":"https://example.org/signature"}
		]}
	]`, manifest, manifest, manifest+".sig.json")
	http.DefaultClient = &http.Client{Transport: discoveryTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	for _, current := range []string{"0.2.2", "0.2.3"} {
		got, err := Discover(context.Background(), "https://github.com/example/neptune", "neptune", current)
		if err != nil || got.AvailableVersion != "0.2.3" || got.UpdateAvailable != (current == "0.2.2") {
			t.Fatalf("current %s: unexpected Neptune candidate %+v, %v", current, got, err)
		}
	}
}

func TestDiscoveryIgnoresProviderOrderForeignDraftAndPrerelease(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	http.DefaultClient = &http.Client{Transport: discoveryTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.github.com/repos/example/kernel/releases?per_page=100" {
			t.Fatalf("wrong registry repository: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[
   {"tag_name":"kernel-v1.0.9"}, {"tag_name":"kernel-v99.0.0","draft":true},
   {"tag_name":"kernel-v98.0.0","prerelease":true}, {"tag_name":"kernel-v1.2.0-rc.1"},
   {"tag_name":"volt-v99.0.0"}, {"tag_name":"v99.0.0"}, {"tag_name":"kernel-v01.3.0"},
   {"tag_name":"kernel-v1.0.10"}, {"tag_name":"kernel-v1.0.8"}]`))}, nil
	})}
	result, err := Discover(context.Background(), "https://github.com/example/kernel", "kernel", "1.0.9")
	if err != nil || result.AvailableVersion != "1.0.10" || !result.UpdateAvailable {
		t.Fatalf("%+v %v", result, err)
	}
	for _, current := range []string{"1.0.10", "1.0.11", "2.0.0"} {
		result, err = Discover(context.Background(), "https://github.com/example/kernel", "kernel", current)
		if err != nil || result.UpdateAvailable {
			t.Fatalf("reinstall/downgrade for %s: %+v %v", current, result, err)
		}
	}
}

func TestDiscoveryRetriesTransientProviderFailure(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	calls := 0
	http.DefaultClient = &http.Client{Transport: discoveryTransport(func(_ *http.Request) (*http.Response, error) {
		calls++
		if calls < 3 {
			return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[{"tag_name":"updater-v0.6.5"}]`))}, nil
	})}
	result, err := Discover(context.Background(), "https://github.com/example/updater", "updater", "0.6.5")
	if err != nil || calls != 3 || result.AvailableVersion != "0.6.5" || result.UpdateAvailable {
		t.Fatalf("transient registry failure was not recovered: calls=%d candidate=%+v err=%v", calls, result, err)
	}
}

func TestDiscoveryDoesNotRetryRateLimit(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	calls := 0
	http.DefaultClient = &http.Client{Transport: discoveryTransport(func(_ *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Remaining": []string{"0"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	_, err := Discover(context.Background(), "https://github.com/example/updater", "updater", "0.6.5")
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("rate limit must remain visible without a retry: calls=%d err=%v", calls, err)
	}
}
