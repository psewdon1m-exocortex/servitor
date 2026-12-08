package releaseauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

const maxServitorPayload = 256 << 20

var servitorReleaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type ServitorManifest struct {
	Schema   string `json:"schema"`
	Product  string `json:"product"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Artifact string `json:"artifact"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

// VerifyServitorPayload authenticates the manifest before using its artifact
// name. It accepts a pre-installed Servitor trust key, or the incumbent Updater
// key on hosts entering the same release lineage through the signed bridge.
func VerifyServitorPayload(directory, trustDirectory, platform string) (ServitorManifest, error) {
	return verifyServitorPayload(directory, trustDirectory, platform, io.Discard)
}

func verifyServitorPayload(directory, trustDirectory, platform string, snapshot io.Writer) (ServitorManifest, error) {
	if platform != "linux-amd64" && platform != "linux-arm64" {
		return ServitorManifest{}, errors.New("unsupported Servitor release platform")
	}
	manifestPath := filepath.Join(directory, "servitor-release-"+platform+".json")
	manifest, err := readReleaseFile(manifestPath, 2<<20)
	if err != nil {
		return ServitorManifest{}, err
	}
	envelope, err := readReleaseFile(manifestPath+".sig.json", 16<<10)
	if err != nil {
		return ServitorManifest{}, err
	}
	key, err := readReleaseFile(filepath.Join(trustDirectory, "servitor.pem"), 16<<10)
	if errors.Is(err, os.ErrNotExist) {
		key, err = readReleaseFile(filepath.Join(trustDirectory, "updater.pem"), 16<<10)
	}
	if err != nil {
		return ServitorManifest{}, fmt.Errorf("load pinned Servitor release key: %w", err)
	}
	if err := VerifyBytes(manifest, envelope, key); err != nil {
		return ServitorManifest{}, err
	}

	var release ServitorManifest
	decoder := json.NewDecoder(bytes.NewReader(manifest))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&release); err != nil {
		return ServitorManifest{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ServitorManifest{}, errors.New("unexpected data after Servitor manifest")
	}
	if release.Schema != "exocortex.servitor.release.v1" || release.Product != "servitor" || release.Platform != platform || !servitorReleaseVersion.MatchString(release.Version) ||
		release.Artifact != "servitor-"+release.Version+"-"+platform+".tar.gz" || release.Size <= 0 || release.Size > maxServitorPayload {
		return ServitorManifest{}, errors.New("Servitor release manifest identity mismatch")
	}
	archive, err := openReleaseFile(filepath.Join(directory, release.Artifact), maxServitorPayload)
	if err != nil {
		return ServitorManifest{}, err
	}
	defer archive.Close()
	hash := sha256.New()
	if size, err := io.Copy(io.MultiWriter(hash, snapshot), io.LimitReader(archive, maxServitorPayload+1)); err != nil || size != release.Size || hex.EncodeToString(hash.Sum(nil)) != release.SHA256 {
		return ServitorManifest{}, errors.New("Servitor release archive size or checksum mismatch")
	}
	return release, nil
}

func readReleaseFile(path string, limit int64) ([]byte, error) {
	file, err := openReleaseFile(path, limit)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("release file exceeds its size limit or could not be read")
	}
	return data, nil
}

func openReleaseFile(path string, limit int64) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		file.Close()
		return nil, errors.New("release file is not a bounded regular file")
	}
	return file, nil
}
