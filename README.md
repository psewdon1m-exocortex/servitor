# Servitor

Host lifecycle, signed service updates and Linux backup for Exocortex.

**Exocortex status** · Production core

[Documentation](docs/README.md) · [Releases](https://github.com/psewdon1m-exocortex/servitor/releases)

Servitor combines the Exocortex host lifecycle service and the Linux backup worker. [The migration contract](docs/SERVITOR-MIGRATION.md) describes the signed-release transition and adoption of existing installations. The procedures below cover the current console and document the remaining compatibility paths.

> Documentation authority: the workspace-wide [Part 00](https://github.com/psewdon1m-exocortex/general/blob/main/PART_00_SYSTEM_UNIFICATION_SPECIFICATION.md)
> and its applicable Parts are normative. This repository documents
> Servitor-specific details only; a conflict is corrected here and a material
> implementation difference follows the Part 00 divergence protocol.

## Required pre-push gate

After native checks and before every push, complete the checks required by
[Part 06 — Unified acceptance checklist](https://github.com/psewdon1m-exocortex/general/blob/main/PART_06_UNIFIED_ACCEPTANCE_CHECKLIST.md) and run the versioned policy in
`.github/pre-push-gate.json` through `scripts/pre-push-gate.py`. CI repeats the
gate on `main`. Security is always reviewed; backup/restore, service updates, embedded
Documentation and affected technical docs are reviewed when relevant. Apply
SEO/GEO checks to intentionally public/indexable surfaces and concealment,
crawler and probe-resistance checks to private or authenticated surfaces.
Every area requires `PASS` evidence or a reasoned `N/A`.

## Required pre-release known-problem gate

Before a service-qualified release is finalized, evaluate every active ID in
[Part 12](https://github.com/psewdon1m-exocortex/general/blob/main/PART_12_KNOWN_DEPLOYMENT_AND_OPERATIONS_PROBLEMS.md) against the exact candidate. Retain
`known-problems-report.json` bound to the service revision, qualified tag,
immutable central-documentation revision and catalog digest. Missing, stale,
failed, unknown or unsupported `N/A` evidence blocks publication. The protected release workflow enforces this report before stable publication.

Servitor applies verified releases of Exocortex head services and shared host
agents. One daemon serves every registered head on the host. Root operators
manage those components through `sudo servitor tui`. Existing installations
can use the compatible `sudo updater tui` command. A narrow Neptune remote bridge still handles
commands accepted before the service-facing update controls were removed; new
release operations originate in the host TUI.

Every VPS that hosts Kernel, Perimetr, or another supported head has its own
Servitor process:

```text
operator browser -> head web UI -> local Unix socket -> Servitor -> local Docker
                                      |
                                      +-> host Kernel machine connection (host release URLs)
```

Kernel and Perimetr may be on different VPSs and behind different SNI names.
Each Servitor daemon manages only the Compose projects registered on its own
host. When several heads share a VPS, one Servitor process serves them through
separate registered head
profiles and separate control tokens.

Installing a second head on the same VPS does **not** start a second Servitor
daemon. The installer takes a host-wide lock, preserves a newer installed
binary, adds or updates the head profile in the shared registry, and restarts
the single `updater.service`. Both heads use the same Unix socket but have
different `UPDATER_HEAD_ID` and `UPDATER_CONTROL_TOKEN` values. Running two
independent Servitor daemons with the default paths is intentionally rejected
by the Unix-socket collision.

## Configuration

Servitor has its own root-owned, mode-`0600`
`/etc/exocortex/updater/.env`. It contains daemon settings such as
its socket, state, retention and registry paths; it never absorbs another
service's secrets. A separate root-owned registry maps a head ID to that
head's existing, independently managed environment file:

```sh
sudo servitor register-head kernel /opt/exocortex/kernel/.env
sudo servitor register-head perimetr /opt/exocortex/perimetr/.env
```

The head environment supplies `KERNEL_URL`, `KERNEL_SERVICE_TOKEN`,
`UPDATER_CONTROL_TOKEN`, Compose paths, the image variable and health/restore
URLs. Application release discovery follows that service's scoped Register
configuration. Servitor and its shared components use the host release source configuration.
`/etc/exocortex/updater-host.json` holds the Servitor Kernel URL, host ID, protected machine-token file path, and per-component TUI
fallback URLs. A live authenticated Kernel Register result takes priority.
Only a transport outage or unconfigured host connection permits the fallback;
invalid reachable data and verification failures stop the operation.

`UPDATER_IMAGE_VARIABLE` and `UPDATER_VERSION_VARIABLE` identify the head's
image and installed-version keys. Servitor changes them in one atomic `.env`
rewrite and restores both values during rollback, so release discovery never
reports a successfully installed release as still pending.

Self-update reads `repositories.servitor.url` when available. The existing
`repositories.updater.url` still works until the operator configures the new
reference. Deploy the corresponding Kernel machine-policy change before
switching the Register.

## Installation

Install an explicit signed Servitor release with its own bootstrap. For
version 0.6.28 on a supported Linux AMD64 host:

```sh
curl -fsSL https://github.com/psewdon1m-exocortex/servitor/releases/download/servitor-v0.6.28/bootstrap.sh | sudo sh
sudo servitor status
```

The Part 04 target is a prepare/edit/install boundary. Servitor currently has no
operator-input field and its bootstrap installs the daemon immediately after
verification; this is a documented service-specific variation, not permission
for head-service bootstraps to start their applications. If an operator input
is added later, Servitor must adopt the normal two-stage flow before release.

The protected release job keeps Servitor's private signing key in GitHub
Secrets, derives its public counterpart and embeds only the public key in that
versioned bootstrap. On a clean host bootstrap creates
`/etc/exocortex/release-trust/updater.pem`, verifies
`updater-release.json` before trusting its artifact locations, and only then
accepts the installer's pinned public keys for the backup compatibility path,
Gryphon and Wyvern.
The installer writes all four keys under `/etc/exocortex/release-trust`, creates
the Servitor `.env`, and installs the daemon. Any existing mismatching key
fails closed. Installation requires no `scp`, manual release-key fingerprint
or separately downloaded public key.

## Installation with a head

Kernel and Perimetr release bundles may contain the compatibility binary, unit and
installer after their release CI verifies the exact Servitor pin.
After configuring the head's own `.env`, their `install.sh` can install the
verified Servitor and the head containers. The installer preserves Servitor's
independent trust and `.env` boundaries. Older head bundles use this
on-disk installer path:

```sh
sudo ./updater/install.sh kernel /opt/exocortex/kernel/.env
```

If Servitor is absent, the head UI can still show available releases. It
disables installation until the host daemon is available.

## Update guarantees

Head releases use module-scoped tags. Saturn is resolved only from
`saturn-vMAJOR.MINOR.PATCH`; a legacy repository-wide `vMAJOR.MINOR.PATCH` tag
is not an installable Saturn release. Saturn updates replace the `api`,
`worker` and loopback-only `web` services. Servitor leaves the
server-managed Nginx in place.

- no arbitrary command, image or URL is accepted from a head;
- release metadata is accepted only from HTTPS GitHub repositories;
- Helper trust is carried by the installer verified using the public key
  embedded in the exact Servitor bootstrap; a
  public key beside a helper artifact is never accepted as its trust source;
- the compose archive must match the SHA-256 stored in the selected manifest;
- the selected image is pulled by immutable digest;
- one signed-receipt ZIP is saved by the operator before mutation; no server archive is retained;
- existing persistent Docker volumes are preserved;
- local and optional public health checks gate success;
- a failed health check restores the previous image and imports the backup;
- request IDs are idempotent and job state survives Servitor restarts.
- daemon reconciliation repairs a running registered head automatically when
  its Servitor, backup worker or Gryphon socket directory points at an obsolete
  bind-mount inode. The helper units also preserve their runtime directories
  across normal restarts, so an update does not ordinarily require container
  recreation.
- Gryphon Linux updates resolve `repositories.gryphon.url`, verify the
  `exocortex.gryphon.release.v1` manifest and archive checksum, atomically swap
  `/usr/local/lib/gryphon/app` together with the verified systemd unit, and
  roll back both when the client-socket health probe does not recover.
- On adopted hosts the backup worker is updated through Servitor. On hosts
  still running the legacy worker, use **Servitor → Backup worker** in
  `sudo servitor tui` for its release operations. The root-owned remote bridge remains for commands accepted before the
  service update controls were removed; service tokens cannot start new
  backup worker release checks or updates. Repository resolution, manifest/checksum
  verification, atomic executable/unit replacement, health check and rollback
  remain inside Servitor.

The worker retains at most 20 finished job metadata records, bounded by 30 days.
Retention is enforced on daemon startup and every minute, including jobs
created from the host TUI; unfinished jobs and recovery material needed by an
active operation are not pruned.
ZIP bytes are cleared from RAM when an operation terminates. Later recovery
requires uploading the original operator-held ZIP. The systemd journal is rate-limited to 200 messages per
30 seconds. Unit-level safety defaults remain declared in `updater.service`;
`/etc/exocortex/updater/.env` is the Servitor daemon environment file and head
settings remain in each head's own `.env`.

A single-container update can briefly return HTTP 502 from the public reverse
proxy while the target API is being replaced. This does not determine the
result of the durable Servitor job: reconnect, read its terminal state and
verify the running version before starting another update.
Running work in other services is not stopped. Processes that already resolved
their configuration may continue with in-memory values; fresh resolution waits
for Kernel and Volt.

## CLI

The built-in terminal console manages Servitor, Gryphon, Wyvern and Window.
Open **Servitor → Backup worker** to review backup status, link a registered
service to Saturn or manage the worker's independent recovery archive.

```sh
sudo servitor tui
servitor tui --demo
servitor tui --no-color --demo
```

Each Servitor, Backup worker, Gryphon, Wyvern and Window screen owns its independent host
recovery pipeline. Create only the identities for services installed on that
host, then enter that service's one-time setup code in its **Configure … recovery storage** action. Saturn's HTTPS origin comes from Servitor's own Kernel Register. A saved origin supports outages; an explicit advanced origin override supports recovery. Servitor exchanges each code
independently and keeps the resulting producer token in a separate root-owned
file. **Create … recovery archive** quiesces only the selected service, creates
one authenticated encrypted `.exorecovery` file and uploads it through Saturn
Gateway:

```text
backups/updater/<server-id>/<year>/<month>/<day>/...
backups/neptune/<server-id>/<year>/<month>/<day>/...
backups/gryphon/<server-id>/<year>/<month>/<day>/...
backups/wyvern/<server-id>/<year>/<month>/<day>/...
backups/window/<server-id>/<year>/<month>/<day>/...
```

When configured, `updater`, `neptune`, `gryphon`, `wyvern` and `window` use distinct
folders directly under `backups`; a missing service needs no empty identity or
folder. The stable server ID partitions hosts inside each matching folder.

New archives use an independent generated recovery key for each service, stored under `<StateDir>/recovery-keys/<service>.json` with mode 0600. Use **Export recovery key to private file** once and keep that file outside the host; producer-token rotation does not change the key. The operator API never returns the key. To restore, download one archive through the owner file manager, install the matching trusted binary/unit, and choose **Restore … recovery archive** with an exported key file, or leave the key path empty to use this host’s key. **Restore legacy archive with passphrase** reads existing password-encrypted scoped archives. The archive header is cryptographically bound to its
service; restoring one service transactionally replaces only that service's
roots and cannot erase neighboring helper state. The former Saturn browser
form and service-facing host-recovery route are intentionally absent.
Legacy combined v1 archives remain accepted by the root CLI for migration;
new exports always use the selected service's scoped format.

Window's recovery contract is identity-only: exactly the public forced-command
PC pairing in `/var/lib/window-ssh/.ssh/authorized_keys`, or an explicit empty
identity when unpaired. Restore replaces that identity and verifies the exact
fingerprint and closed grant through Window's root-only Unix API. Access leases,
live output, audit/test results, the PC's private key, operator SSH credentials,
passwords and executable deployment files are excluded. Export briefly restarts
Window and closes any grant. An older archive may reselect an older paired PC;
review the identity and open a fresh grant manually after restore. A legacy
combined archive without Window state preserves the current Window identity.
These root recovery actions appear in the full `sudo servitor tui`, and are
deliberately absent from the restricted `updater tui -window` operator console.
See [Window recovery](docs/WINDOW_RECOVERY.md) for compatibility and local checks.

Use arrows, Enter and Esc; Tab moves between form fields. The demo uses
synthetic data and needs neither root nor installed services. In normal mode,
the console connects to the separate root-only operator socket. Install the
matching Servitor binary and systemd unit before using it. Accepted jobs continue
after the SSH session closes; reopen operation history to observe their result.
Each component has its own editable fallback repository. The Servitor section
also configures its machine connection to Kernel using a private token-file
reference. Checks and host installations work with zero registered heads.
Backup schedules are edited in each owning service's Settings; Saturn retains
the authoritative policy revision and fleet observation. Wyvern has shared runtime diagnostics,
Kernel/Adapter management, client grants and signed lifecycle operations.
Its external configuration remains authoritative in Kernel/Volt; updating the
runtime never rolls those services back.
See [Terminal console](docs/TUI.md) for actions, trust boundaries, terminal
compatibility and verification. An ordinary SSH PTY is required; Termius itself
does not need an Exocortex plugin.

```text
servitor serve
servitor register-head <id> <env-file>
servitor status
servitor jobs
servitor update [--head <id>]
servitor host configure-kernel --url <https-origin> --token-file <protected-file> [host-id]
servitor backup install [--head <id>]
servitor backup install --bundle <signed-helper-directory>
servitor gryphon install [--head <id>]
servitor gryphon install --bundle <signed-helper-directory>
servitor gryphon repair
servitor gryphon link --head <id>
servitor backup enroll --head <id> --project <id> --export-url <loopback-url>
servitor backup doctor
servitor backup adopt [--rollback]
servitor version
```

`gryphon link --head` provisions one registered head's scoped Gryphon client;
the optional `--head` on the CLI `gryphon install` also provisions that client
after host installation. Adapter registration and the owner's one-time
`/link CODE` pairing occur only in the root TUI. Host TUI install/check/update
operations need no head selection.

An interrupted first Gryphon installation retains the signed candidate and
blocks another install or update. After correcting the systemd failure, run
`sudo servitor gryphon repair` to resume that candidate and verify its admin
socket and installed version.

`servitor backup install` uses the compatibility worker release
allowed by the already trusted, signed Neptune manifest when it is absent and
uses rollback-safe executable and systemd-unit replacement for later upgrades.
The trusted key comes from the Servitor installation. `servitor backup enroll`
reads a 15-minute single-use Saturn code from standard input, creates isolated
local tokens, registers the project, updates its existing `.env`, and recreates
only that service container. On an adopted host, registration uses
`servitor-backupd` with the same local project registry and socket.

Installed service heads may invoke the equivalent enrollment through the authenticated local Unix socket. The API accepts only the registered head/project pair, a loopback export URL and a 32-character one-time Saturn code; it creates a durable background job and never stores the code. A consuming installer can provision the host backup worker using the signed compatibility bundle. If the agent is absent on an older or damaged host, repair or root TUI installation restores it before enrollment.

`servitor update` is operator-triggered. It verifies the selected Servitor release,
atomically replaces the binary, restarts the systemd unit, verifies the Unix
socket health endpoint and restores the previous binary if verification fails.

The current six-service deployment, trust, recovery and acceptance contract is documented in [Deployment readiness](DEPLOYMENT_READINESS.md).

## Unified updates (protocol 2)

See [Update protocol, saved ZIP and first migration](docs/UPDATE-PROTOCOL.md).
The UI uses Updater **0.6.17**, an exact selected version, the standard ZIP saved
on the operator PC, and durable status/progress for application releases.
Updater, Neptune, Gryphon and Wyvern release operations use the root TUI.
No update ZIP is retained on the application host.

Updater 0.6.6 reports the specific host release-check failure in the root TUI,
retries brief GitHub release API interruptions, and applies job-history
retention to host TUI operations as well as application updates.

Updater 0.6.8 first publishes Window support as a shared, independently signed host diagnostic
agent. The root TUI manages its release source, installation, pairing, timed
read grant, emergency revocation and observed operator shell. Window has no
application consumer dependencies in this release.
Updater 0.6.9 also supports Window's exact-version first install on a host
whose reachable Kernel Register has no Window repository key. Rerun the signed
Window bootstrap after updating Updater; ordinary TUI release checks still
require that Register key or an unavailable Kernel connection with a configured
fallback. See [deployment readiness](DEPLOYMENT_READINESS.md).
The 0.6.8 signed install archive keeps the 0.6.6 member set so an existing
Updater can self-update; its installer embeds the pinned Window public key.
The release workflow runs CI and the pinned Part 12 gate before exposing its
signing key, compares signed code with the checked candidate, verifies signed
assets, and checks anonymous downloads before attaching the final report.

Updater 0.6.5 prepares and permits Wyvern's dedicated journald policy directory
inside the daemon sandbox. A failed Wyvern activation can then restore the
previous managed runtime without an interactive repair command.

Updater 0.6.4 waits for Saturn's Compose readiness window after replacement and
rollback. If readiness still fails, the durable job records the HTTP status and
safe database, storage and worker check codes when the endpoint supplies them.

Updater 0.6.0 checks deployment and environment directories for sandbox write
access before recording a host mutation. If a rollback fails, the job retains
both the original update error and the rollback error. A signed same-version
self-update and the installer also repair a stale `updater.service` unit; the
daemon must be healthy after its restart before the repair is accepted.

Hosts still running 0.5.1 need the signed one-time
[0.5.1 → 0.6.0 recovery bridge](docs/RECOVER-0.5.1-TO-0.6.0.md) before normal
self-update can resume.
