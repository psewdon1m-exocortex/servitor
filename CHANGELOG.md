# Changelog

## 0.6.34

- Execute a prepared Mastermind version return through the group update engine. Apply rechecks the completed update for the same head and the exact digest of its previous signed release.

## 0.6.33

- Prepare the Backup enrollment directories for the `neptune-clients` group before redeeming a one-time code. A clean host can then read each project registration with the same permissions as an existing host.
- Resolve only the Saturn hostname and port during Backup enrollment. A head can enroll with the two discovery grants and its existing service-specific permissions.

## 0.6.32

- Accept the registered Mastermind Core's read-only Gryphon socket and head-scoped credentials during group update and rollback.
- Verify independently versioned Bridge and Weaver in the signed Mastermind group while preserving the previous release format.

## 0.6.18 — Servitor transition

- Keep the existing Updater release channel and signing pin for in-place upgrades.
- Install the `servitor` command and ship signed Servitor payloads for Linux amd64 and arm64.
- Adopt an enrolled Neptune backup worker under `servitor-backup.service` with the existing registration and durable state. Restore the original unit on failed identity checks or explicit rollback.
- Verify the signed release, native systemd adoption, replay, restart, rollback and resumption from existing Neptune state.

## 0.6.17 — 2026-10-11

- Retry transient Saturn host-recovery requests with bounded backoff while
  preserving the existing operation deadline.
- Reconcile lost create, chunk and completion acknowledgements without
  duplicating uploaded bytes or replacing committed archives.
- Cancel only the producer's unfinished Saturn reservation after a terminal
  publication failure, with server-side expiry as the unavailable-host fallback.
- Qualify discovery through Kernel's machine identity and exercise the real
  Saturn HTTP, PostgreSQL and filesystem path for every host-recovery scope.

## 0.6.16 — 2026-10-11

- Send resumable host recovery chunks with `application/offset+octet-stream`
  so Saturn accepts uploads from every host service, including Window.
- Qualify the Go publisher against Saturn's actual Nest/Fastify HTTP server,
  covering independent enrollment, stored bytes, receipt checks, replay,
  decryption and isolated restoration for all five scopes.

## 0.6.15 — 2026-10-11

- Add an independent Window recovery scope that preserves only its canonical
  forced-command public pairing, including an explicit unpaired snapshot.
- Verify restored Window identity and closed access through the broker API,
  with transactional rollback and interruption recovery isolated from sibling
  host services.
- Expose Window recovery only in the full root operator TUI, retain the legacy
  four-scope archive contract and document the qualification procedure.

## 0.6.14 — 2026-10-10

- Preserve completed and failed host-owned operation history across scoped and
  legacy recovery without accepting arbitrary headless job metadata.
- Verify service-isolated recovery archives end to end, including resumed
  uploads, remote receipt identity, independent keys and health-check rollback.
- Keep latest-version update retries idempotent after the selected release has
  been resolved and recorded on the job.
- Permit the Window operator account to run only grant-gated, read-only
  `window diagnose` commands and surface them in the restricted TUI.

## 0.6.13 — 2026-10-09

- Add scoped, remotely stored host-recovery archives for Updater, Neptune,
  Gryphon and Wyvern, with independent managed recovery keys.
- Resolve Saturn recovery storage through Updater's Kernel machine identity,
  retaining an explicit operator-controlled fallback for outages.
- Add root-operator and TUI flows for configuring storage, exporting keys,
  creating archives and restoring scoped host state.

## 0.6.12 — 2026-10-02

- Expose the restricted Window operator console through the concise
  `updater tui -window` flag and align the installed `windowops` sudo policy.

## 0.6.11 — 2026-10-02

- Add a root-only, preview-and-confirm Docker image cleanup flow that preserves
  current and previous deployment generations for offline rollback.
- Persist immutable previous-image references outside bounded job history and
  verify historical images before rollback mutates a deployment.
- Provision a separate `windowops` account with narrowly scoped access to the
  restricted Window operator TUI, pairing and bounded test capture.

## 0.6.10 — 2026-10-02

- Add an authenticated, durable Neptune unlink operation that disables the
  project policy, disconnects the remote service binding, removes local scoped
  state and preserves an auditable terminal job result.
- Keep shared-agent release management in the root Updater TUI while service
  Settings own scoped enrollment, policy and unlink workflows.

## 0.6.9 — 2026-10-01

- Allow Window's root-only exact-version bootstrap command to install from its
  seeded host repository when a reachable Kernel Register has no Window key.
  Updater still verifies the exact signed release and asset digests. Ordinary
  TUI discovery and updates continue to fail closed on incomplete Register data.

## 0.6.8 — 2026-10-01

- Restore the package build umask after creating the temporary pre-signing
  key; keep the failed `updater-v0.6.7` tag immutable and unpublished.

## 0.6.7 — 2026-10-01

- Add Window as a separately signed, shared host diagnostic agent with root
  TUI pairing, timed read grants, emergency revocation and observed shell.
- Provision its dedicated SSH identity and pinned release trust during Updater
  installation; verify Window releases and roll back failed activations.
- Allow first-time Window pairing through an existing operator's password SSH
  login and root CLI; later Codex reads still use the dedicated SSH key.
- Keep the 0.6.7 install archive compatible with 0.6.6 self-update by embedding
  the Window public trust anchor in the signed installer script.

## 0.6.6 — 2026-09-29

- Show the bounded underlying error when a host TUI release check fails, and
  retry short GitHub release API transport and 5xx interruptions without
  retrying rate limits or invalid responses.
- Enforce the existing 20-job/30-day retention policy on daemon startup and
  each maintenance pass, including successful host TUI operations.
- Document transient public HTTP 502 responses during single-container updates
  and the durable-job recovery path.

## 0.6.5 — 2026-09-29

- Allow the Updater daemon to atomically write Wyvern's namespaced journald
  policy during activation and rollback. Prepare that narrow directory during
  signed host installation so service updates can recover inside the sandbox.

## 0.6.4 — 2026-09-29

- Wait through Saturn's API and worker readiness window after replacement and
  rollback, allowing cold startup after its offline migration.
- Include bounded, allowlisted readiness check states in failed update jobs so
  operators can distinguish slow startup from a failed dependency without
  exposing arbitrary health response content.

## 0.6.3 — 2026-09-29

- Give host components their own Kernel machine connection and per-component
  root TUI fallback sources, with live Kernel priority and no head requirement.
- Install signed pinned Neptune and Gryphon bundles for application installers;
  reuse healthy shared instances and require an explicit host update before a
  consumer that pins a newer helper can install.
- Enroll Wyvern through a host-bound machine principal without an operator
  Access Key, preserving pending connection and client-link states.

## 0.6.2 — 2026-09-29

- Preserve Wyvern's UID 10001 ownership of its bind-mounted runtime socket
  directories by letting `updater wyvern prepare-runtime` manage them instead
  of systemd `RuntimeDirectory=`.

## 0.6.1 — 2026-09-28

- Resolve `repositories.wyvern.url` from Kernel Register together with the
  other supported release repository metadata.
- Document and validate the signed one-time recovery path for Updater 0.5.1
  hosts that cannot extract the published 0.6.0 Wyvern trust member.

## 0.6.0 — 2026-09-28

- Manage shared Wyvern releases through the typed component-update path and
  install its public release key from the signed Updater bundle.
- Apply paired client identity to Gryphon and Wyvern service bindings while
  retaining host-scoped helper ownership.
- Manage saved-copy Mastermind group updates through the unified durable job
  protocol.
- Accept `wyvern.pem` in bootstrap and self-update archive verification so the
  0.6.0 installer can consume the trust bundle it publishes.

## 0.5.1 — 2026-09-27

- Preflight writable deployment and environment paths before recording a head
  mutation, preserve rollback errors and repair stale Updater systemd units.

## 0.5.0 — 2026-09-27

- Add `updater tui`, an arrow-key operator console for local Updater, Neptune
  and Gryphon management, with a root-only administrative socket, masked
  credential forms, durable job observation and a service-free demo mode.
- Add PTY and operator socket isolation checks; keep the existing machine API
  service-scoped and leave Neptune scheduling in Saturn.
- Standardize update discovery and durable jobs for heads and shared helpers.
- Require one saved standard ZIP and a signed receipt before a head update;
  keep rollback bytes in RAM/tmpfs and persist only recovery metadata.
- Verify the exact running version after activation. Read released Gryphon's
  in-process version from its admin status socket for backward compatibility.
- Migrate retained legacy backups and recover interrupted jobs without copying
  application secrets into deployment metadata.

## 0.4.9

- Permit atomic replacement of Saturn's `/etc/vault/.env.production` inside
  the otherwise strict Updater systemd filesystem sandbox.

## 0.4.8

- Stop requiring or applying Saturn's retired embedded Caddy configuration;
  Saturn releases now update Compose only while server Nginx remains
  operator-owned.
- Preserve rollback compatibility with legacy Saturn deployment snapshots
  without recreating the retired Caddyfile.

## 0.4.7

- Preserve Neptune and Gryphon runtime directories across service restarts so
  running containers retain their Unix-socket bind mounts.
- Install verified helper systemd units together with helper upgrades and roll
  back both the unit and executable/application if activation fails.
- Detect and repair stale Updater, Neptune and Gryphon socket-directory mounts
  for every running registered head.

## 0.4.6

- Limit Kernel resolution to supported release repository URLs and Saturn enrollment coordinates; never retrieve unrelated application credentials. Reject Kernel HTTP redirects before forwarding credentials.

- Authorize signed Chronos/Laboratory release scopes and reuse shared helpers with explicit consumer capabilities.
- Support Chronos Neptune/Gryphon and Laboratory Neptune lifecycle through head interfaces.
- Apply signed head Compose/env defaults while retaining operator values and full rollback state.
- Add head update/failure recovery and capability regressions; preserve migrations from 0.4.3 and 0.4.4.

Normative behavior is governed by [Part 00 — system unification
specification](https://github.com/psewdon1m-exocortex/general/blob/main/PART_00_SYSTEM_UNIFICATION_SPECIFICATION.md); changelog
entries are historical evidence and do not override it.

## 0.4.5

- Discover and fetch Gryphon releases only from the canonical
  `gryphon-vMAJOR.MINOR.PATCH` namespace.
- Discover and fetch the Linux artifact from Neptune's unified
  `neptune-vMAJOR.MINOR.PATCH` release.
- Reject the superseded platform-qualified helper tag namespaces.

## 0.4.4

- Restore group-readable Neptune project and credential files even when a head
  installer invokes enrollment under a restrictive umask.
- Force-recreate only the enrolled head service so atomically replaced Neptune
  credentials are mounted immediately without restarting unrelated services.

## 0.4.3

- Publish a standalone exact-version bootstrap with embedded RSA release trust.
- Require service trust to be pinned before release verification; a key beside
  a manifest is never accepted as a first-install trust anchor.
- Preserve the Updater, Neptune and Gryphon public trust files through head
  installs, Debian installs and Updater self-update, and own a separate
  root-only Updater environment.

## 0.4.2

- Bootstrap and pin missing public release keys from the same HTTPS GitHub
  release before verified first installation of Neptune or Gryphon.
- Carry the Updater public key inside the signed installation bundle so a new
  host needs no manual release-trust provisioning.

## 0.4.1

- Restart Saturn's loopback-only `web` service during update and rollback;
  public TLS and ingress remain owned by the server-managed Nginx.

## 0.4.0

- Resolve Saturn releases exclusively from module-scoped
  `saturn-vMAJOR.MINOR.PATCH` tags.
- Preserve the existing signed manifest, immutable image, backup and rollback
  verification boundaries while rejecting the legacy unscoped `v` tag.

## 0.3.0

- Bootstrap the host-wide Neptune Linux daemon from its checksummed release stream.
- Redeem short-lived Saturn enrollment codes and register isolated project credentials with one command.
- Add `updater neptune doctor` and permit rollback-safe Neptune binary replacement from the hardened service.
- Add a token-isolated local bridge used by Neptune to apply an update queued in Saturn Synchronization; the endpoint can replace only the Neptune Linux component.

## 0.2.2

- Detect head containers that retained an obsolete updater socket directory
  bind mount and force-recreate only those services when the daemon starts.

## 0.2.1

- Restore keyless Sigstore bundles for release artifacts so Updater 0.1.x can
  cryptographically verify and install the current Updater before applying
  releases that use the simplified 0.2.x trust model.

## 0.2.0

- Simplify the early-stage release trust model to HTTPS, release identity,
  SHA-256 checksums and immutable OCI image digests.
- Remove the Cosign binary, Sigstore cache and detached-bundle requirement
  from installation, head updates and Updater self-update.
- Keep the 128 MiB head bundle limit and preserve the Unix-socket directory
  across service restarts.

## 0.1.2

- Accept head-service compose bundles up to 128 MiB. The former self-contained
  installer bundles were larger than the original 32 MiB limit.
- Preserve `/run/exocortex` across Updater service restarts so running head
  containers retain access to the recreated Unix socket.

## 0.1.1

- Give Cosign a writable operation-local home for its Sigstore trust cache
  while keeping `/root` inaccessible to the updater systemd sandbox.

## 0.1.0

- Local Unix-socket update API with registered head profiles.
- Signed release resolution through Kernel Register with last-known-good cache.
- Mandatory backups, immutable image digests, health checks and rollback.
- Manual, verified `updater update` self-update.
