package release

import "strings"

// ServitorTagVersion reads the two stable tag families used by the host service.
func ServitorTagVersion(tag string) (string, bool) {
	version, ok := strings.CutPrefix(tag, "servitor-v")
	if !ok {
		version, ok = strings.CutPrefix(tag, "updater-v")
	}
	return version, ok && Stable(version)
}

// PreferServitorTag selects the newest version and prefers the canonical tag
// when the two families publish the same version.
func PreferServitorTag(candidate, incumbent string) bool {
	version, ok := ServitorTagVersion(candidate)
	if !ok {
		return false
	}
	current, validIncumbent := ServitorTagVersion(incumbent)
	return !validIncumbent || Upgrade(version, current) ||
		version == current && strings.HasPrefix(candidate, "servitor-v") && !strings.HasPrefix(incumbent, "servitor-v")
}
