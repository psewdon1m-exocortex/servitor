#!/usr/bin/env bash
set -euo pipefail

version="${1:?version is required}"
output="${2:-release-artifacts}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repository="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"
tag="${SERVITOR_RELEASE_TAG:-updater-v$version}"

[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$ ]] || {
  echo "Version must be semantic, for example 1.2.3" >&2
  exit 2
}
if [[ "$tag" != "servitor-v$version" && "$tag" != "updater-v$version" ]]; then
  echo "Release tag must identify the exact Servitor version" >&2
  exit 2
fi

mkdir -p "$root/$output"
public_key="${RELEASE_PUBLIC_KEY_FILE:-$root/$output/updater.pem}"
[[ -f "$public_key" ]] || {
  echo "Updater release public key must be exported before building artifacts" >&2
  exit 3
}
wyvern_public="${WYVERN_RELEASE_PUBLIC_KEY_FILE:-$root/release-trust/wyvern.pem}"
[[ -f "$wyvern_public" ]] || { echo "Provide the pinned Wyvern public release key" >&2; exit 3; }
window_public="${WINDOW_RELEASE_PUBLIC_KEY_FILE:-$root/release-trust/window.pem}"
[[ -f "$window_public" ]] || { echo "Provide the pinned Window public release key" >&2; exit 3; }
window_public_b64="$(base64 -w0 "$window_public")"
[[ "$window_public_b64" =~ ^[A-Za-z0-9+/=]+$ ]] || { echo "Invalid Window public release key encoding" >&2; exit 3; }
for helper in neptune gryphon; do
  [[ -f "$root/release-trust/$helper.pem" ]] || {
    echo "Pinned $helper release public key is missing" >&2
    exit 3
  }
done
binary="$root/$output/updater-linux-amd64"
(
  cd "$root"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath -ldflags "-s -w -X main.version=${version}" \
    -o "$binary" ./cmd/servitor
)

binary_sha="$(sha256sum "$binary" | awk '{print $1}')"
(
  cd "$root/$output"
  printf '%s  %s\n' "$binary_sha" updater-linux-amd64 > updater-linux-amd64.sha256
)

debroot="$(mktemp -d)"
stage="$(mktemp -d)"
trap 'rm -rf "$debroot" "$stage"' EXIT
mkdir -p "$debroot/DEBIAN" "$debroot/usr/bin" "$debroot/lib/systemd/system"
mkdir -p "$debroot/usr/share/exocortex-updater/systemd" "$debroot/usr/share/exocortex-updater/release-trust"
sed "s|__WINDOW_PUBLIC_KEY_BASE64__|$window_public_b64|" "$root/install.sh" > "$debroot/usr/share/exocortex-updater/install.sh"
cp "$root/systemd/updater.service" "$debroot/usr/share/exocortex-updater/systemd/"
cp "$public_key" "$debroot/usr/share/exocortex-updater/release-trust/updater.pem"
cp "$root/release-trust/neptune.pem" "$root/release-trust/gryphon.pem" "$debroot/usr/share/exocortex-updater/release-trust/"
cp "$wyvern_public" "$debroot/usr/share/exocortex-updater/release-trust/wyvern.pem"
cp "$window_public" "$debroot/usr/share/exocortex-updater/release-trust/window.pem"
sed "s/^Version: .*/Version: $version/" \
  "$root/packaging/control" > "$debroot/DEBIAN/control"
cp "$root/packaging/postinst" "$debroot/DEBIAN/postinst"
cp "$binary" "$debroot/usr/bin/updater"
cp "$root/systemd/updater.service" "$debroot/lib/systemd/system/"
chmod 0755 "$debroot/DEBIAN/postinst" "$debroot/usr/bin/updater"
dpkg-deb --build --root-owner-group \
  "$debroot" "$root/$output/updater_${version}_amd64.deb"
(
  cd "$root/$output"
  sha256sum "updater_${version}_amd64.deb" > "updater_${version}_amd64.deb.sha256"
)

mkdir -p "$stage/updater/systemd" "$stage/updater/release-trust"
cp "$binary" "$stage/updater/updater-linux-amd64"
sed "s|__WINDOW_PUBLIC_KEY_BASE64__|$window_public_b64|" "$root/install.sh" > "$stage/updater/install.sh"
cp "$root/systemd/updater.service" "$stage/updater/systemd/"
cp "$public_key" "$stage/updater/release-trust/updater.pem"
cp "$root/release-trust/neptune.pem" "$root/release-trust/gryphon.pem" "$stage/updater/release-trust/"
cp "$wyvern_public" "$stage/updater/release-trust/wyvern.pem"
chmod 0755 "$stage/updater/"{install.sh,updater-linux-amd64}
tar -czf "$root/$output/updater-${version}-install.tar.gz" -C "$stage" updater
installer_sha="$(sha256sum "$root/$output/updater-${version}-install.tar.gz" | awk '{print $1}')"
(
  cd "$root/$output"
  sha256sum "updater-${version}-install.tar.gz" > "updater-${version}-install.tar.gz.sha256"
)

cat > "$root/$output/updater-release.json" <<EOF
{
  "schema_version": 1,
  "service": "updater",
  "version": "$version",
  "binary": {
    "url": "https://github.com/${repository}/releases/download/${tag}/updater-linux-amd64",
    "sha256": "$binary_sha"
  },
  "installer": {
    "url": "https://github.com/${repository}/releases/download/${tag}/updater-${version}-install.tar.gz",
    "sha256": "$installer_sha"
  }
}
EOF
