#!/usr/bin/env bash
set -euo pipefail

assets=$(realpath "${1:?legacy Neptune asset directory required}")
bundle=$(realpath "${2:?Servitor payload required}")
trust=$(realpath "${3:?pinned Neptune trust file required}")
compatibility=$(realpath "${4:?Servitor compatibility installer required}")
signed_bundle=${5:-}
if [[ -n "$signed_bundle" ]]; then signed_bundle=$(realpath "$signed_bundle"); fi
mismatched_bundle=${6:-}
if [[ -n "$mismatched_bundle" ]]; then mismatched_bundle=$(realpath "$mismatched_bundle"); fi
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

if [[ $EUID != 0 || $(cat /proc/1/comm) != systemd || $(cat /etc/servitor-qa-id) != isolated-servitor-systemd-fixture ]]; then
  echo 'This test requires a dedicated root-owned systemd fixture' >&2
  exit 1
fi
for path in /etc/neptune /var/lib/neptune /usr/local/lib/neptune /usr/local/lib/servitor \
            /etc/systemd/system/neptune.service /etc/systemd/system/updater.service; do
  [[ ! -e $path && ! -L $path ]] || { echo "Fixture path already exists: $path" >&2; exit 1; }
done

temp=$(mktemp -d)
cleanup() {
  if (( $? != 0 )); then
    systemctl status updater.service neptune.service servitor-backup.service --no-pager || true
    journalctl -u updater.service -u neptune.service -u servitor-backup.service -n 90 --no-pager || true
  fi
  systemctl stop updater.service servitor-backup.service neptune.service 2>/dev/null || true
  rm -rf -- "$temp"
}
trap cleanup EXIT

python3 - "$assets" "$trust" "$temp" <<'PY'
import base64, hashlib, json, pathlib, subprocess, sys, tarfile
assets, trust, out = map(pathlib.Path, sys.argv[1:])
manifest = assets / 'neptune-linux-release-linux-x64.json'
envelope = json.loads((assets / (manifest.name + '.sig.json')).read_bytes())
assert envelope['schema'] == 'exocortex.release-signature.v1'
assert envelope['algorithm'] == 'RSA-PSS-SHA256'
assert hashlib.sha256(subprocess.check_output(['openssl', 'pkey', '-pubin', '-in', trust, '-outform', 'DER'])).hexdigest() == envelope['key_id']
signature = out / 'neptune.sig'
signature.write_bytes(base64.b64decode(envelope['signature'], validate=True))
subprocess.run(['openssl', 'dgst', '-sha256', '-verify', trust, '-signature', signature, '-sigopt',
                'rsa_padding_mode:pss', '-sigopt', 'rsa_pss_saltlen:32', manifest], check=True)
value = json.loads(manifest.read_bytes())
assert value['artifact'] == 'neptune-linux-0.2.2-linux-x64.tar.gz'
assert (value['product'], value['version'], value['runtime']) == ('neptune-linux', '0.2.2', 'linux-x64')
archive = assets / value['artifact']
assert archive.stat().st_size == value['size']
assert hashlib.sha256(archive.read_bytes()).hexdigest() == value['sha256']
with tarfile.open(archive) as payload:
    for name in ('neptuned', 'neptune.service', 'appsettings.json'):
        matches = [member for member in payload if member.name in (name, './' + name)]
        assert len(matches) == 1 and matches[0].isfile(), name
        (out / name).write_bytes(payload.extractfile(matches[0]).read())
PY

for group in updater neptune neptune-clients; do getent group "$group" >/dev/null || groupadd --system "$group"; done
id neptune >/dev/null 2>&1 || useradd --system --gid neptune --home /var/lib/neptune --shell /usr/sbin/nologin neptune
install -d /usr/local/lib/neptune /usr/local/lib/updater /etc/exocortex/updater /opt/exocortex /var/lib/window-ssh \
  /etc/systemd/journald@wyvern.conf.d
install -d -o root -g neptune -m 0750 /etc/neptune
install -d -o neptune -g neptune -m 0700 /var/lib/neptune
install -m 0755 "$temp/neptuned" /usr/local/lib/neptune/neptuned
sed -i '/^\[Service\]$/a Environment=Neptune__KernelOrigin=https://127.0.0.1:9' "$temp/neptune.service"
install -m 0644 "$temp/neptune.service" /etc/systemd/system/neptune.service
install -m 0640 -o root -g neptune "$temp/appsettings.json" /etc/neptune/appsettings.json
printf 'Neptune__RegistryPath=/var/lib/neptune/projects.json\n' >/etc/neptune/neptune.env
chmod 0640 /etc/neptune/neptune.env
chown root:neptune /etc/neptune/neptune.env

identity=client-6134ad28bc10400f81e1005a66345c58
printf '%s\n' "$identity" >/var/lib/neptune/client-instance-id
chown neptune:neptune /var/lib/neptune/client-instance-id
chmod 0600 /var/lib/neptune/client-instance-id
for scope in kernel control export producer; do
  printf 'fixture-%s-01234567890123456789012345678901\n' "$scope" >"/etc/neptune/$scope.token"
  chmod 0640 "/etc/neptune/$scope.token"
  chown root:neptune "/etc/neptune/$scope.token"
done
cat >"$temp/project.env" <<'EOF'
NEPTUNE_BACKUP_EXPORT_URL=http://127.0.0.1:9/synthetic-export
NEPTUNE_CONTROL_TOKEN_FILE=/etc/neptune/control.token
NEPTUNE_EXPORT_TOKEN_FILE=/etc/neptune/export.token
NEPTUNE_SATURN_TOKEN_FILE=/etc/neptune/producer.token
NEPTUNE_SATURN_SLUG=existing-saturn-project
EOF
/usr/local/lib/neptune/neptuned register-project kernel "$temp/project.env"
chown neptune:neptune /var/lib/neptune/projects.json*

tar -xOf "$bundle" servitor/servitor >"$temp/servitor"
chmod 0755 "$temp/servitor"
install -m 0755 "$temp/servitor" /usr/bin/updater
install -m 0644 "$root/systemd/updater.service" /etc/systemd/system/updater.service
printf 'UPDATER_STATE_DIR=/var/lib/updater\n' >/etc/exocortex/updater/.env
if ! systemctl cat docker.service >/dev/null 2>&1; then
  cat >/etc/systemd/system/docker.service <<'EOF'
[Service]
Type=oneshot
ExecStart=/bin/true
RemainAfterExit=yes
EOF
fi
systemctl daemon-reload
systemctl start updater.service
systemctl enable --now neptune.service

health() {
  for _ in {1..80}; do
    if curl -fsS --unix-socket /run/neptune/neptuned.sock http://localhost/v1/health 2>/dev/null | grep -Fq "$identity"; then return 0; fi
    sleep .25
  done
  return 1
}
project_status() {
  curl -fsS --unix-socket /run/neptune/neptuned.sock \
    -H "X-Neptune-Token: $(cat /etc/neptune/control.token)" "http://localhost/v1/projects/${1:-kernel}/status"
}
pid() { systemctl show "$1" --property MainPID --value; }

health
project_status >"$temp/before.json"
before=$(pid neptune.service)
[[ $before -gt 1 ]]
sha256sum /var/lib/neptune/projects.json /var/lib/neptune/client-instance-id /etc/neptune/*.token >"$temp/state.sha256"

"$temp/servitor" backup adopt
health
project_status >"$temp/after.json"
adopted=$(pid servitor-backup.service)
[[ $adopted -gt 1 && $adopted != "$before" && $adopted == "$(pid neptune.service)" ]]
cmp "$temp/before.json" "$temp/after.json"
sha256sum -c "$temp/state.sha256"
cmp /usr/local/lib/neptune/neptuned /usr/local/lib/servitor/servitor-backupd
"$temp/servitor" backup adopt
[[ $adopted == "$(pid servitor-backup.service)" ]]

tar -xzf "$compatibility" -C "$temp"
sh "$temp/updater/install.sh" --prepare-host "$temp/updater/updater-linux-amd64"
[[ $(readlink /etc/systemd/system/neptune.service) == servitor-backup.service ]]
[[ $adopted == "$(pid servitor-backup.service)" && $adopted == "$(pid neptune.service)" ]]
project_status >"$temp/after-preparation.json"
cmp "$temp/before.json" "$temp/after-preparation.json"
sha256sum -c "$temp/state.sha256"
echo 'Host update preparation preserved the adopted unit, process and registration'

systemctl restart servitor-backup.service
health
restarted=$(pid servitor-backup.service)
[[ $restarted -gt 1 && $restarted != "$adopted" && $restarted == "$(pid neptune.service)" ]]
"$temp/servitor" backup adopt --rollback
health
! systemctl is-active --quiet servitor-backup.service
restored=$(pid neptune.service)
[[ $restored -gt 1 && $restored != "$restarted" ]]
project_status >"$temp/rolled-back.json"
cmp "$temp/before.json" "$temp/rolled-back.json"
sha256sum -c "$temp/state.sha256"
printf 'Systemd adoption, repeat, restart and rollback passed (PIDs %s %s %s %s)\n' "$before" "$adopted" "$restarted" "$restored"

if [[ -n "$signed_bundle" ]]; then
  "$temp/servitor" backup install --payload "$signed_bundle"
  health
  [[ $(pid servitor-backup.service) == "$(pid neptune.service)" ]]
  tar -xOf "$bundle" servitor/servitor-backupd | cmp - /usr/local/lib/servitor/servitor-backupd
  project_status >"$temp/signed-worker-status.json"
  python3 - "$temp/before.json" "$temp/signed-worker-status.json" "$signed_bundle/servitor-release-linux-amd64.json" <<'PY'
import json, pathlib, sys
before, after, manifest = [json.loads(pathlib.Path(path).read_bytes()) for path in sys.argv[1:]]
assert before.pop('version') == '0.2.2'
assert after.pop('version') == manifest['version']
assert before == after, 'Signed worker did not preserve registered project status'
PY
  sha256sum -c "$temp/state.sha256"
  "$temp/servitor" backup adopt --rollback
  health
  [[ $(pid neptune.service) -gt 1 ]]
  sha256sum -c "$temp/state.sha256"
  echo 'Signed worker handoff and rollback preserved the registered project and client identity'

  "$temp/servitor" backup adopt
  pre_upgrade=$(pid servitor-backup.service)
  printf 'Neptune__RegistryPath=/var/lib/neptune/projects.json\n' >/etc/neptune/neptune.env
  "$temp/servitor" backup upgrade --payload "$signed_bundle"
  grep -Fxq 'Neptune__KernelOrigin="https://127.0.0.1:9"' /etc/neptune/neptune.env
  upgraded=$(pid servitor-backup.service)
  [[ $upgraded -gt 1 && $upgraded != "$pre_upgrade" && $upgraded == "$(pid neptune.service)" ]]
  project_status >"$temp/upgraded-status.json"
  cmp "$temp/signed-worker-status.json" "$temp/upgraded-status.json"
  tar -xOf "$bundle" servitor/systemd/servitor-backup.service | cmp - /etc/systemd/system/servitor-backup.service
  "$temp/servitor" backup upgrade --payload "$signed_bundle"
  [[ $upgraded == "$(pid servitor-backup.service)" ]]
  if [[ -n "$mismatched_bundle" ]]; then
    if "$temp/servitor" backup upgrade --payload "$mismatched_bundle" >"$temp/mismatched.log" 2>&1; then
      echo 'Accepted a signed archive whose running worker reported another version' >&2
      exit 1
    fi
    grep -F 'the previous version was restored' "$temp/mismatched.log"
    project_status >"$temp/upgrade-rollback-status.json"
    cmp "$temp/upgraded-status.json" "$temp/upgrade-rollback-status.json"
    tar -xOf "$bundle" servitor/servitor-backupd | cmp - /usr/local/lib/servitor/servitor-backupd
    tar -xOf "$bundle" servitor/systemd/servitor-backup.service | cmp - /etc/systemd/system/servitor-backup.service
  fi
  sha256sum -c "$temp/state.sha256"
  "$temp/servitor" backup adopt --rollback
  health
  sha256sum -c "$temp/state.sha256"
  echo 'Canonical worker upgrade, idempotence and version-mismatch rollback preserved the existing registration'
fi

"$temp/servitor" backup adopt
mv /usr/local/lib/neptune/neptuned "$temp/retired-neptuned"
systemctl restart servitor-backup.service
health
sha256sum -c "$temp/state.sha256"
sed 's/^NEPTUNE_SATURN_SLUG=.*/NEPTUNE_SATURN_SLUG=new-saturn-project/' "$temp/project.env" \
  >"$temp/new-project.env"
install -m 0640 -o root -g neptune "$temp/new-project.env" /etc/neptune/new-project.env
worker=$(pid servitor-backup.service)
runuser -u neptune -g neptune -G neptune-clients -- env HOME=/var/lib/neptune \
  DOTNET_BUNDLE_EXTRACT_BASE_DIR=/var/cache/neptune \
  /usr/local/lib/servitor/servitor-backupd register-project new-project /etc/neptune/new-project.env
project_status new-project >"$temp/new-status.json"
project_status >"$temp/existing-status.json"
cmp "$temp/before.json" "$temp/existing-status.json"
health
[[ $worker -gt 1 && $worker == "$(pid servitor-backup.service)" ]]
tail -n +2 "$temp/state.sha256" | sha256sum -c -
echo 'Existing project and identity preserved, and new project registered without the legacy executable'
