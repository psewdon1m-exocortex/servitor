#!/usr/bin/env bash
set -euo pipefail

bundle=$(realpath "$1")
cli=$(realpath "$2")
if [[ $EUID != 0 || $(cat /proc/1/comm) != systemd ||
      $(cat /etc/servitor-qa-id 2>/dev/null) != isolated-servitor-systemd-fixture ]]; then
  echo 'This test requires a dedicated root-owned systemd fixture' >&2
  exit 1
fi
[[ ! -e /usr/local/lib/neptune/neptuned && ! -e /usr/local/lib/servitor/servitor-backupd ]]
if systemctl is-active --quiet neptune.service servitor-backup.service; then
  echo 'A backup worker already owns the fixture' >&2
  exit 1
fi

assert_helper_mounts() {
  local supervisor_executable supervisor_pid attempt
  supervisor_executable=$(readlink -f /usr/bin/updater)
  for attempt in {1..40}; do
    supervisor_pid=$(systemctl show --value --property=MainPID updater.service)
    if [[ "$supervisor_pid" -gt 1 && $(readlink -f "/proc/$supervisor_pid/exe") == "$supervisor_executable" ]]; then
      break
    fi
    sleep 0.25
  done
  [[ "$supervisor_pid" -gt 1 && $(readlink -f "/proc/$supervisor_pid/exe") == "$supervisor_executable" ]]
  python3 - "$supervisor_pid" <<'PYTHON'
import os
import stat
import sys
from pathlib import Path

pid = int(sys.argv[1])
if pid < 2:
    raise SystemExit("The updater main process is not running")
process_root = Path("/proc") / str(pid) / "root"
for name in ("neptune", "gryphon", "gryphon-admin", "wyvern", "wyvern-admin"):
    host = Path("/run") / name
    visible = process_root / "run" / name
    original, effective = host.lstat(), visible.lstat()
    if not stat.S_ISDIR(effective.st_mode) or (original.st_dev, original.st_ino) != (effective.st_dev, effective.st_ino):
        raise SystemExit(f"The updater mount is not the host runtime directory: {name}")
    if os.statvfs(visible).f_flag & os.ST_RDONLY:
        raise SystemExit(f"The updater runtime directory is read-only: {name}")
if not os.statvfs(process_root / "etc").f_flag & os.ST_RDONLY:
    raise SystemExit("The updater filesystem protection is disabled")
print("Updater helper mounts are writable and the rest of the system remains protected")
PYTHON
}
assert_helper_mounts

temp=$(mktemp -d)
cleanup() {
  if (( $? != 0 )); then
    systemctl status servitor-backup.service --no-pager || true
    journalctl -u servitor-backup.service -n 60 --no-pager || true
  fi
  systemctl stop servitor-backup.service 2>/dev/null || true
  rm -rf -- "$temp"
}
trap cleanup EXIT
trap 'printf "Signed backup install assertion failed at line %s\n" "$LINENO" >&2' ERR

platform=linux-amd64
manifest="servitor-release-$platform.json"
archive=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["artifact"])' "$bundle/$manifest")
[[ "$archive" =~ ^servitor-[0-9]+\.[0-9]+\.[0-9]+-linux-amd64\.tar\.gz$ ]]
cp "$bundle/$manifest" "$bundle/$manifest.sig.json" "$bundle/$archive" "$temp/"
printf 'not signed\n' >> "$temp/$archive"
if "$cli" backup install --payload "$temp"; then
  echo 'The backup installer accepted a modified archive' >&2
  exit 1
fi
[[ ! -e /usr/local/lib/servitor/servitor-backupd ]]

install -m 0600 /dev/null /etc/exocortex/updater-host.json
printf '{"kernel_url":"https://127.0.0.1:9"}\n' >/etc/exocortex/updater-host.json
[[ ! -e /etc/neptune/neptune.env ]]

"$cli" backup install --payload "$bundle"
"$cli" backup doctor | grep -Fq 'waiting for Kernel configuration'
grep -Fxq 'Neptune__KernelOrigin="https://127.0.0.1:9"' /etc/neptune/neptune.env
systemctl is-enabled --quiet servitor-backup.service
pid=$(systemctl show --value --property=MainPID servitor-backup.service)
[[ "$pid" -gt 1 && $(readlink -f "/proc/$pid/exe") == /usr/local/lib/servitor/servitor-backupd ]]
[[ $(systemctl show --value --property=MainPID neptune.service) == "$pid" ]]
[[ ! -e /usr/local/lib/neptune/neptuned ]]
socket_inode=$(stat -c %i /run/neptune)
curl -fsS --max-time 5 --unix-socket /run/neptune/neptuned.sock http://backup.local/v1/health > "$temp/first.json"

"$cli" backup install --payload "$bundle"
[[ $(systemctl show --value --property=MainPID servitor-backup.service) == "$pid" ]]
install -m 0640 -o root -g neptune /dev/null /etc/neptune/kernel.token
printf 'fixture-backup-kernel-credential\n' >/etc/neptune/kernel.token
systemctl restart servitor-backup.service
"$cli" backup doctor | grep -Fq 'backup worker is healthy'
for attempt in {1..40}; do
  if curl -fsS --max-time 2 --unix-socket /run/neptune/neptuned.sock http://backup.local/v1/health > "$temp/restarted.json" 2>/dev/null; then
    break
  fi
  sleep 0.25
done
[[ $(stat -c %i /run/neptune) == "$socket_inode" ]]
[[ $(systemctl show --value --property=Id neptune.service) == servitor-backup.service ]]
assert_helper_mounts
python3 - "$temp/first.json" "$temp/restarted.json" "$bundle/$manifest" <<'PY'
import json
import sys
from pathlib import Path

first, second, manifest = [json.loads(Path(path).read_bytes()) for path in sys.argv[1:]]
assert first['status'] == second['status'] == 'ok'
assert first['version'] == second['version'] == manifest['version']
assert first['client_instance_id'] == second['client_instance_id']
assert first['policy_protocol'] == second['policy_protocol'] == 1
assert first['kernel_configured'] is False and second['kernel_configured'] is True
print('Signed worker install, reuse and restart passed with one worker and the same client identity')
PY
