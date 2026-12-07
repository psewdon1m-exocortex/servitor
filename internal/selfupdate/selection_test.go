package selfupdate

import "testing"

func TestSelfUpdateUsesExactStableSelection(t *testing.T) {
	releases := []githubRelease{{TagName: "updater-v0.4.9"}, {TagName: "updater-v99.0.0", Prerelease: true}, {TagName: "v99.0.0"}, {TagName: "updater-v0.5.0-rc.1"}, {TagName: "updater-v0.5.0"}, {TagName: "updater-v98.0.0", Draft: true}}
	for _, item := range []struct{ requested, tag string }{{"", "updater-v0.5.0"}, {"0.4.9", "updater-v0.4.9"}, {"0.5.0", "updater-v0.5.0"}, {"0.5.0-rc.1", ""}, {"99.0.0", ""}, {"0.5.1", ""}} {
		selected := selectRelease(releases, item.requested)
		if item.tag == "" {
			if selected != nil {
				t.Fatalf("invalid candidate selected: %+v", selected)
			}
		} else if selected == nil || selected.TagName != item.tag {
			t.Fatalf("wrong exact release for %s: %+v", item.requested, selected)
		}
	}
}

func TestServitorReleaseTagTransition(t *testing.T) {
	catalog := []githubRelease{
		{TagName: "servitor-v0.6.25"},
		{TagName: "updater-v0.6.25"},
		{TagName: "updater-v0.6.24"},
		{TagName: "servitor-v0.6.27", Prerelease: true},
		{TagName: "servitor-v0.6.28", Draft: true},
		{TagName: "servitor-v0.6.29-rc.1"},
	}
	for request, expected := range map[string]string{
		"":                 "servitor-v0.6.25",
		"0.6.25":           "servitor-v0.6.25",
		"updater-v0.6.25":  "updater-v0.6.25",
		"updater-v0.6.24":  "updater-v0.6.24",
		"servitor-v0.6.25": "servitor-v0.6.25",
	} {
		picked := selectRelease(catalog, request)
		if picked == nil || picked.TagName != expected {
			t.Errorf("selectRelease(%q) = %+v, want %s", request, picked, expected)
		}
	}
	if picked := selectRelease([]githubRelease{{TagName: "servitor-v0.6.25"}, {TagName: "updater-v0.6.26"}}, ""); picked == nil || picked.TagName != "updater-v0.6.26" {
		t.Fatalf("newer legacy tag lost to an older canonical tag: %+v", picked)
	}
}
