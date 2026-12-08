#!/usr/bin/env bash
set -euo pipefail

version=${1:?version is required}
platform=${2:?linux-amd64 or linux-arm64 is required}
output=${3:?output directory is required}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

[[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || { echo 'A numeric release version is required' >&2; exit 2; }
case $platform in
  linux-amd64) architecture=amd64; runtime=linux-x64 ;;
  linux-arm64) architecture=arm64; runtime=linux-arm64 ;;
  *) echo 'Unsupported Servitor platform' >&2; exit 2 ;;
esac
mkdir -p "$output"
output=$(cd "$output" && pwd)
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT

install -d "$stage/servitor/systemd"
(
  cd "$root"
  CGO_ENABLED=0 GOOS=linux GOARCH="$architecture" go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$stage/servitor/servitor" ./cmd/servitor
)
(
  cd "$root/backup"
  CI=true dotnet publish src/Servitor.Backup.Worker/Servitor.Backup.Worker.csproj -c Release -r "$runtime" \
    --self-contained true -p:Version="$version" -p:PublishSingleFile=true -p:DebugType=None \
    -p:ArtifactsPath="$stage/obj" -o "$stage/worker"
)
install -m 0755 "$stage/worker/servitor-backupd" "$stage/servitor/servitor-backupd"
install -m 0644 "$stage/worker/appsettings.json" "$stage/servitor/backup-appsettings.json"
install -m 0644 "$root/systemd/servitor.service" "$root/systemd/servitor-backup.service" "$stage/servitor/systemd"

name="servitor-$version-$platform.tar.gz"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -czf "$output/$name" -C "$stage" servitor
read -r archive_sha256 _ < <(sha256sum "$output/$name")
archive_size=$(stat -c %s "$output/$name")
printf '%s  %s\n' "$archive_sha256" "$name" > "$output/$name.sha256"
cat > "$output/servitor-release-$platform.json" <<EOF
{
  "schema": "exocortex.servitor.release.v1",
  "product": "servitor",
  "version": "$version",
  "platform": "$platform",
  "artifact": "$name",
  "size": $archive_size,
  "sha256": "$archive_sha256"
}
EOF
