package config

import (
	"os"
	"path/filepath"
)

// ServitorManagesBackup reports whether the Linux worker has been adopted.
func ServitorManagesBackup() bool {
	if os.Getenv("SERVITOR_MANAGED_BACKUP") == "true" {
		return true
	}
	target, err := os.Readlink("/etc/systemd/system/neptune.service")
	return err == nil && filepath.Base(target) == "servitor-backup.service"
}
