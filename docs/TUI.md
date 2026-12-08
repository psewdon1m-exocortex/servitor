# Servitor terminal console

## Operations

Open `sudo servitor tui` on the Linux host. The Servitor entry shows the
running version, its Kernel connection and the configured release source.
**Servitor → Backup worker** opens the integrated worker's status and actions.
The owning service sets its backup schedule in Settings → Backup. Saturn
records the applied schedule and the results.

For existing installations, use the [Servitor migration guide](SERVITOR-MIGRATION.md)
before changing the backup worker or the host package. The restricted Window
account still uses the executable allowed by its installed sudoers rule.

## Original implementation decision


The operator requested an Updater-bundled, arrow-key console for Updater,
Neptune and Gryphon, later extended by the accepted Wyvern integration plan. The console
runs on the Linux host over an ordinary SSH PTY, including Termius. It ships in
the existing binary and release, as `sudo servitor tui`. `servitor tui --demo`
uses synthetic data and never contacts a service or changes the host.

This implements the terminal profile authorized in the September 19, 2026
conversation. Browser pixel/font/layout requirements are translated to terminal
cells, one accent, visible text focus and a compact single-column layout. The
service-agent ownership and update-verification contracts remain authoritative.

## Applicability and baseline

| Central Part | Application to this change |
| --- | --- |
| 00 | Existing working-tree changes and protocol 2 are the baseline; implementation, tests and limitations are recorded here. |
| 01 | Terminal-specific layout, arrows/Enter/Esc/Tab, narrow viewport, text status and safe input. The terminal selects the font. |
| 02 | Bounded, sanitized status and job summaries. Credentials never enter terminal history or job output. Existing job retention remains in force. |
| 03 | Recovery adds a versioned, service-bound encrypted archive format. Every installed host service has an independent one-time Saturn setup code and Gateway namespace; new archives use a generated persistent per-service key, exported to a private file for off-host recovery. |
| 04 | Included in the existing Updater binary and installer; a separate private operator socket is added to the systemd runtime directories. No public listener. |
| 05 | Existing signed helper installation/update paths, exact version checks, host mutation lock and durable jobs are reused. No head-service update/restore UI. |
| 06 | Targeted API/security/UI tests, complete Go checks, build and PTY exercise; no push or release is performed. |
| 07 | Root-only operator socket, separate from sockets mounted by service containers; typed operations and bounded bodies, no arbitrary shell commands. |
| 08 | Not applicable: no public/indexable web surface is added. |
| 09 | One host Updater; helper enrollment/installation/update only. The owning service edits its Neptune schedule; Saturn stores the authoritative revision and shows fleet state. |
| 10 | Agent states, separate adapter registration, explicit mutation confirmation and durable results adapted to the terminal. |
| 11 | No deployment-topology change beyond the private local operator entry point. |
| 12 | No release qualification is claimed. Socket isolation, stale socket handling, actual version checks and reconnect are covered at the changed boundaries. |

The baseline has an existing Go CLI, service-scoped HTTP over Unix sockets,
durable helper update jobs, Neptune initialization and Gryphon adapter registration.
Its working tree already contains protocol-2 work. The console adds an operator
adapter without replacing those changes or bypassing service token checks.

## Implementation and acceptance plan

1. Add a typed root-only operator API and client, including bounded observed
   component state, eligible registered heads, bot summaries and job history.
2. Reuse existing helper operations and release checks; supply stable request
   IDs and never tie accepted jobs to the UI/SSH process lifetime.
3. Add the arrow-key console, masked credential forms, confirmation, reconnect,
   explicit demo mode and built-in operator help.
4. Test authorization, validation, idempotency, credential/terminal-output
   safety, keyboard navigation, narrow/short/large resize, reconnect and PTY
   behavior. Build the Linux binary and run the complete existing Go suite.

## Compatibility and recovery

The console and daemon ship together. An older daemon without the operator
socket reports unavailable; the existing CLI remains available for diagnosis.
After a self-update the console reconnects and reads the durable job result;
relaunch the console to use the newly installed UI code. Closing the console
does not cancel accepted jobs. A host/daemon failure follows the existing job
reconciliation and rollback rules, rather than claiming automatic resume for
every operation.

No new database migration is required. Rolling back the Servitor executable and
unit removes the console entry point; existing job metadata stays compatible.
The new socket contains no persisted configuration or credentials.

Window installation provisions the separate `windowops` SSH account and a
sudoers rule allowing only `updater tui -window`, Window key pairing,
bounded test capture and grant-gated `window diagnose` read operations. A new
account starts with password login disabled; root sets its password or installs
an SSH public key before the first Termius login.
Window recovery storage, archive creation/restoration and private key export
are available only in the full root TUI. Recovery restores only the public PC
pairing, including an unpaired snapshot, and always closes the grant. The
restricted `windowops` console deliberately excludes these recovery actions.

The restricted TUI opens directly in Window, cannot navigate to other
components and still uses the same root-owned operator socket. The technical
`window` account remains the forced-command MCP reader.
If a Window release check receives Kernel HTTP 403, the operator must grant
the Servitor machine principal access to `repositories.window.url` in Kernel.
The configured Window fallback URL cannot override a reachable denial.

## Terminal contract

From the Servitor component, **Review Docker image storage** displays a bounded
cleanup plan. Enter opens a separate confirmation. The daemon recomputes the
plan under its host operation lock and removes at most 12 reviewed image IDs
without force. Registered current and previous generations remain local;
unregistered repositories, containers, volumes, build cache and logs are not
cleaned. If no previous generation can be established, that repository has no
cleanup candidates. The image generation ledger is stored independently of
the bounded job history. Window's `window_storage` tool offers read-only disk
and Docker usage diagnostics under a temporary grant.

Use arrows to select, Enter to open/confirm and Esc to cancel/back. Tab moves
between form fields. `--no-color` (or `NO_COLOR`) keeps focus/status readable.
ASCII structure is used; no Nerd Font, emoji, mouse or graphics extension is
required. Narrow terminals use stacked navigation. Resize does not submit a
form or reset a secret field. Pasted control sequences cannot invoke actions.

Actual Termius desktop/mobile acceptance must include navigation, paste,
on-screen keyboard, orientation change, network loss and reconnection. A Linux
PTY test exercises terminal behavior but is not evidence of a real Termius run.

## Verification of the original TUI baseline

Verified on September 19, 2026, against the working tree containing protocol-2
and migration work. Tests ran on Linux in WSL; the target remains a Linux host.

| Check | Result |
| --- | --- |
| `go test -count=1 ./...` with Go 1.24.13 and Go 1.26.8 | PASS, including existing packages and the console/API tests. |
| `go vet ./...` and `go mod verify` | PASS. |
| `CGO_ENABLED=0 go build -o /tmp/updater ./cmd/updater` | PASS; Linux amd64 binary produced. |
| `sh -n bootstrap.sh install.sh scripts/build-release.sh` | PASS. |
| Root socket tests, compiled and run as root | PASS: socket modes, actual client/server round trip, collision/path handling, service-mount separation and denial of a UID 65534 peer even with deliberately weakened fixture permissions. |
| Client reconnect after socket replacement | PASS. |
| `python3 scripts/test-tui-pty.py /tmp/updater` | PASS with actual terminal input/output: normal and application-cursor arrows, release check, default cancellation, explicit confirmation, operation receipt, secret paste, resize and terminal restoration. |
| PTY sizes | PASS at 80x24, 40x16, 32x12 and 100x32. |
| Exit behavior | PASS: Ctrl+C and SIGTERM restore termios and the alternate screen; non-PTY input fails before raw mode. |
| `govulncheck` with Go 1.26.8, Linux target | Exit 0, no reachable findings. The report also includes module-level GO-2026-5024 in `golang.org/x/sys/windows`; that Windows package is not imported by the Linux target. |
| `git diff --check` | PASS. |

CI now runs the PTY exercise and privileged socket isolation tests alongside
the existing Go version matrix. Bubble Tea v1 and the selected input libraries
preserve the project's Go 1.24 minimum; dependencies are pinned in `go.mod`
and `go.sum`.

Real Termius desktop/mobile acceptance, live signed-release installation,
Neptune enrollment and Telegram bot registration have not been performed in
this task. The PTY exercise uses synthetic demo operations. API and engine tests
verify the operation contracts without deploying to a live host.

## Pre-push change-impact record

The outgoing TUI changes are based on `b5482cc`. The revision-bound pre-push
report is generated after committing and is repeated by CI for the pushed SHA.

| Required area | Result and evidence |
| --- | --- |
| Backup and restore | PASS: the root UI configures and creates each encrypted service-scoped archive independently, Gateway tests assert the selected `backups/<service>` boundary, cross-scope archives are rejected, and transactional tests prove restoring one scope preserves every neighboring service. |
| Service update | PASS for this branch push: existing typed install/update, signed artifact, version/health and rollback contracts are exercised by the full suite. The console adds no release format. Full live release qualification is not claimed. |
| Operator documentation | PASS: the built-in Help view covers actions, prerequisites, credentials, disconnect and recovery; terminal render tests exercise all screens, including Help. |
| Technical documentation | PASS: Updater README, deployment readiness and this document describe the CLI, socket, limits and test commands. The workspace README already records the new entry point. |
| Security | PASS: strict request/response limits, typed forwarding, input sanitization, secret masking and root peer authorization have positive/negative tests. The pre-push scanner checks outgoing files for high-risk paths and credential patterns. |
| Public SEO/GEO | N/A: Updater has no public/indexable surface. This change adds only a local terminal and Unix socket. |
| Private/concealed exposure | PASS: the operator routes are absent from the service listener, use no TCP listener and reject non-root peers even when fixture filesystem permissions are weakened. Existing service authorization tests remain in the full suite. |

## Implemented operations

| Component | Console actions |
| --- | --- |
| Servitor | Observe process, API and version, configure its Kernel machine connection and fallback repository, manage host recovery and install an exact verified release. |
| Servitor → Backup worker | Observe status, enroll a registered service with its Saturn setup code and local export URL, manage the worker recovery archive and check worker updates. |
| Gryphon | Observe status, install, independently enroll/export/restore Gryphon recovery, list adapters, register a bot and check/confirm updates. |
| Wyvern | Observe runtime/configuration/drain state; install independently, enroll/export/restore Wyvern recovery, connect Kernel, manage Adapters/profiles and clients, and inspect retained host-operation history. |
| Window | Observe the paired PC and diagnostic grant, manage host recovery, and check or install the signed Window release from the root console. |

Servitor uses the authenticated host Kernel Register connection for component
release checks and installations. If Kernel is unavailable, the component's saved root TUI fallback URL is used. No consumer head is needed.
The result shows which source was selected and why a fallback was used. A fresh
Wyvern install can leave Kernel enrollment and client links pending; installing
a consumer later continues those steps when machine authorization is available.
Accepted operations appear in retained job history.
The console reconnects after daemon loss and looks up uncertain requests by
their request ID; it does not automatically resubmit mutations. Diagnostic
instructions remain available when the operator API is unavailable.

### Scoped host recovery workflow

1. In Saturn **Synchronization → Add pipeline**, choose the exact installed host
   service and create its identity. Repeat only for the other services actually
   present on this server, using the same stable Server ID when appropriate.
2. In `sudo servitor tui`, open that component and choose **Configure … recovery
   storage**. Enter the component's setup code. Servitor resolves Saturn's origin
   through its Kernel connection, verifies its namespace and stores its token in an independent mode-`0600` file.
3. Export the generated key with **Export recovery key to private file**, and keep the 0600 file outside this host. Choose **Create … recovery archive** and type the displayed service-specific confirmation. No password is entered. The
   job quiesces only that service and requires matching size, SHA-256 and a
   receipt under its expected top-level folder.
4. For restore, download exactly one `.exorecovery` file through Saturn, copy it
   to a root-readable path on the target host, install the matching trusted
   service, then choose that component's **Restore … recovery archive**. The TUI rejects
   a cross-service header before staging and the transaction cannot replace any
   neighboring service roots.

The private API has `GET /v1/overview`, `GET /v1/bots`, `GET /v1/wyvern`,
`POST /v1/check` and `POST /v1/actions`. Its default socket is
`/run/exocortex-admin/updater.sock`, mode `0600`, with a root peer credential
check. It is outside the service-mounted `/run/exocortex` directory. Requests
are limited to 16 KiB, client responses to 512 KiB, and displayed service, bot
and job lists to 100 items. Job output contains selected metadata and controlled
summaries rather than raw command output.

## Wyvern integration — 2026-09-19

Wyvern is observed through `/run/wyvern-admin/admin.sock`; it does not need a domain. The overview distinguishes an unconfigured process, a configured runtime, degraded configuration freshness and drain. The Adapter view separately checks whether each linked client has a valid enabled Adapter/profile binding. Runtime readiness alone never means every LLM function is configured.

Reload, drain and resume are root operator actions without a selected head. Their confirmation identifies the impact on all local clients. The service-mounted listener exposes none of these routes. Servitor stores the request ID and typed outcome, serializes host operations and returns an existing receipt for retries. The Wyvern producer independently bounds and audits its operations. The catalog response is re-encoded from whitelisted metadata; provider keys, token hashes and credential references are excluded.

Verification: complete Go suite, `go vet`, Linux binary build, focused API/component/console/TUI/recovery race checks and the PTY exercise. Tests cover service-listener denial, unexpected fields, durable receipts, catalog redaction, per-client readiness and shared-scope confirmation. Component/control tests cover activation rollback, interrupted repair, cold/paused updates, CAS publication, enrollment replay, revocation and private link rotation. Recovery tests cover encrypted identity/media metadata archives and legacy roots. Consumer integration is recorded in the Wyvern ledger. These checks use synthetic keys/provider responses and injected host commands; real host and Termius acceptance remain separate.

## Try the console

From the Servitor source checkout on Linux:

```sh
CGO_ENABLED=0 go build -o /tmp/servitor ./cmd/servitor
/tmp/servitor tui --demo
python3 scripts/test-tui-pty.py /tmp/servitor --output /tmp/servitor-tui-check
```

Demo mode needs no root privileges or running services. To administer the host,
install the matching daemon binary and systemd unit through the existing
Servitor release path, open an SSH PTY, and run `sudo servitor tui`. The daemon
provides the private socket; starting the UI alone does not upgrade an older
daemon. Add `--no-color` for monochrome rendering.

Saturn origin resolution uses Servitor’s own Kernel Register by default. The normal recovery registration form contains only the service’s setup code. Its machine principal requires exactly `services.saturn.sni` and `services.saturn.port` for that lookup; a missing grant returns HTTP 403. The separate **Advanced: recovery Saturn origin override** action accepts an explicit HTTPS origin. A saved origin is used only when Kernel is unavailable, never after an authorization denial or invalid reachable Register. Restore accepts a key file (empty means this host’s key); old scoped archives use the separate legacy passphrase restore action.

A completed **Configure recovery storage** operation proves enrollment only.
Verify a separate **Create recovery archive** operation reaches COMPLETED and
Saturn has committed its `.exorecovery` file. HTTP 415 during upload indicates
an incompatible chunk media type; updating the publisher preserves the existing
producer identity and recovery key and does not require another setup code.
