package releaseauth

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"strings"
)

// BackupPayload contains the worker files from a verified canonical Servitor bundle.
type BackupPayload struct {
	Manifest ServitorManifest
	Worker   []byte
	Settings []byte
	Unit     []byte
}

func ReadServitorBackupPayload(directory, trustDirectory, platform string) (BackupPayload, error) {
	// Extract from the exact bytes that were hashed. The supplied bundle may
	// reside on a writable filesystem shared with the release preparer.
	snapshot, err := os.CreateTemp("", "servitor-backup-payload-*")
	if err != nil {
		return BackupPayload{}, err
	}
	defer os.Remove(snapshot.Name())
	defer snapshot.Close()
	manifest, err := verifyServitorPayload(directory, trustDirectory, platform, snapshot)
	if err != nil {
		return BackupPayload{}, err
	}
	if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
		return BackupPayload{}, err
	}
	payload := BackupPayload{Manifest: manifest}
	if err := readBackupMembers(snapshot, &payload); err != nil {
		return BackupPayload{}, err
	}
	return payload, nil
}

func readBackupMembers(source io.Reader, payload *BackupPayload) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	defer compressed.Close()
	members := tar.NewReader(io.LimitReader(compressed, maxServitorPayload))
	for {
		header, err := members.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var target *[]byte
		var limit int64 = 1 << 20
		switch strings.TrimPrefix(header.Name, "./") {
		case "servitor/servitor-backupd":
			target, limit = &payload.Worker, 192<<20
		case "servitor/backup-appsettings.json":
			target = &payload.Settings
		case "servitor/systemd/servitor-backup.service":
			target = &payload.Unit
		default:
			continue
		}
		if *target != nil || header.Typeflag != tar.TypeReg || header.Size < 1 || header.Size > limit {
			return errors.New("invalid Servitor backup payload member")
		}
		*target, err = io.ReadAll(members)
		if err != nil {
			return err
		}
	}
	if payload.Worker == nil || payload.Settings == nil || payload.Unit == nil {
		return errors.New("Servitor payload is missing a backup worker, settings or systemd unit")
	}
	return nil
}
