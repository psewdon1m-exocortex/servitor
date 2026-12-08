# Migration to Servitor

Servitor ships the host lifecycle service and the unprivileged backup worker in one payload. The first adoption uses the incumbent Linux worker executable and leaves registrations, data and credentials in their original locations. The release candidate also contains `servitor-backupd` built from the pinned Neptune source. See [the backup worker origin](../backup/README.md).

## Existing host adoption

The initial implementation stages backup adoption separately from the privileged service rename. It is intended for a qualified migration release with both versions available. `servitor backup adopt` takes the existing installation and host-operation locks, records the incumbent worker's client identity and unit, then hands the Unix socket to `servitor-backup.service`. The old unit name becomes an alias. `servitor backup adopt --rollback` reverses the unit handoff without rewinding SQLite or changing the remote registration. A migration left in progress is reconciled before retrying.

The installer and release qualification must exercise an existing host image with registered projects, an archive interrupted at a nonzero offset, an active or scheduled mirror and the Mastermind generation acknowledgment. Verify application updates, recovery backups, reboot persistence and the existing socket mounts before approving rollout. Pending local work keeps its stored identity, archive and original idempotency key.

In 0.6.22, **Servitor → Backup worker** opens the backup controls. Adopted hosts
register new projects through `servitor-backupd`. Existing credentials, project
registry, recovery scope and socket path are preserved. The previous executable
is only needed for rollback after adoption. Return it to
`/usr/local/lib/neptune/neptuned` before rolling back if it was moved aside.

## Install the signed backup worker

After preparing the host with the Servitor installer, use a directory
containing the exact signed Servitor manifest, detached signature and
platform archive. Run:

```sh
sudo servitor backup install --payload /path/to/servitor-release
sudo servitor backup doctor
```

A prepared clean host starts the signed worker as `servitor-backup.service`.
The installer uses the configured host Kernel origin when the worker has no
origin. On a clean host, the worker can start before any project is registered.
`servitor backup doctor` reports that Kernel configuration is pending until
the worker has an HTTPS origin and a credential. First project enrollment uses
the selected head's authorized Kernel connection to complete this setup before
redeeming the Saturn setup code. An operator can also prepare the worker's own
credential at `/etc/neptune/kernel.token` or provide
`Neptune__KernelOrigin` and `Neptune__KernelTokenFile` in
`/etc/neptune/neptune.env`.
The legacy unit name points at the same worker for installed consumers.
The command leaves existing settings in place and starts the same instance
on a repeat. An interrupted clean installation can resume with the same
signed payload. On a host with an active legacy worker, the command uses the
adoption and rollback transaction, retains the original executable, and
checks that the new worker reports the same client identity. An already
adopted healthy worker is reused when a new consumer is installed.

## Release and consumer transition

The signed `servitor-v0.6.28` release publishes `servitor-<version>-<platform>.tar.gz` for AMD64
and ARM64. This payload contains `servitor`, `servitor-backupd` and their units.
The published bootstrap and several consumers still use the separately
signed compatibility installer `updater-<version>-install.tar.gz`, with
the same trust anchor. The compatibility installer does not carry the worker
binary. On a host with an enrolled worker, the adoption command transfers the
existing worker to the Servitor unit and preserves its registration.

Switch consumers to the canonical payload once the clean install, existing
worker migration and rollback lanes have been qualified. Keep each exact old
tag and signed manifest available for older consumers. Hyperion on Windows
uses its own release repository and update contract.

The host test matrix includes Linux amd64 and arm64. Kernel Register names are switched separately by the operator. Keep the existing keys and access grants usable until the installed bridge can resolve the newly configured source. Existing reports, signed manifests and historic recovery archives preserve their original identities.

Servitor 0.6.18 is the first bridge for installed Updater clients and uses
`repositories.updater.url`. Servitor self-update can use the new
`repositories.servitor.url` after upgrading to a build with Register alias
support and deploying the corresponding Kernel machine policy. Hosts running
0.6.18 and older consumers still need the legacy reference. The existing
machine token, Saturn registration and backup state are reused throughout.

## Release tag transition

The `updater-v0.6.26` bridge is reachable from older host release selectors.
For already adopted workers, use 0.6.26 or later. The earlier 0.6.24 installer
could replace the `neptune.service` alias during host preparation.
The terminal console and self-update command accept both stable tag families. They select the newest
version and prefer `servitor-v` when both tags identify the same version.

Release CI binds the bootstrap, compatibility manifest and evidence to the
actual Git tag. Existing installer names and signing keys continue to work
during the bridge. Install the bridge before moving a pinned consumer to the
new tag family, then qualify the consumer's exact tag, manifests and digests.
The bridge does not replace any backup state or Saturn registration.

## Upgrade the enrolled worker

An enrolled worker managed by `servitor-backup.service` can advance to a
newer signed Servitor release from the same verified release directory.

```sh
sudo servitor backup upgrade --payload /path/to/servitor-release
```

The transaction preserves the existing configuration, project credentials
and service alias. Before replacing the unit, Servitor retains the running
worker's Kernel settings when they are missing from its persistent
environment. A configured host origin can replace the historical example
address. Servitor replaces the executable and systemd unit together,
then checks the exact running version and original Saturn client identity. On
failure it restores both files and verifies the previous worker. After an
interruption, repeat the upgrade with the signed payload to reconcile the
recorded replacement. A custom systemd drop-in requires review before upgrade.
