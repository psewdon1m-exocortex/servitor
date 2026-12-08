# Releasing Servitor

The [release standard](https://github.com/psewdon1m-exocortex/general/blob/main/PART_05_CI_RELEASES_AND_LOCAL_UPDATES.md)
defines CI, signing and local update policy. The [Part 12 catalog](https://github.com/psewdon1m-exocortex/general/blob/main/PART_12_KNOWN_DEPLOYMENT_AND_OPERATIONS_PROBLEMS.md)
defines the release checks. The workflow publishes a revision-bound
`known-problems-report.json` with each qualified release.

## Release procedure

1. Run `go test ./...` from the repository root and run the backup worker tests
   with `dotnet test backup/tests/Servitor.Backup.Tests/Servitor.Backup.Tests.csproj -c Release`.
2. Review the changelog and run source CI on the intended `main` commit.
3. Push the service-qualified tag `servitor-vX.Y.Z` pointing to that commit.
4. Wait for the [release workflow](.github/workflows/release.yml). It builds the
   Linux AMD64 and ARM64 packages, checks adoption and rollback under systemd,
   and evaluates Part 12 before entering the protected signing environment.
5. Verify the final signatures, exact asset checksums, qualification report
   and GitHub latest. The release workflow verifies public downloads before
   promotion. Release publication and host deployment are independent.

## Release assets and consumers

The canonical archives are `servitor-X.Y.Z-linux-amd64.tar.gz` and
`servitor-X.Y.Z-linux-arm64.tar.gz`. Each has a signed platform manifest and
SHA-256 checksum. The release also supplies the versioned `bootstrap.sh`
and publishes Sigstore bundles and build provenance.

The compatibility installer `updater-X.Y.Z-install.tar.gz` and its
`updater-release.json` manifest retain their original signed names. The public
trust anchor remains `/etc/exocortex/release-trust/updater.pem`. The signing
identity comes from the protected release environment. Consumers verify the
pinned trust anchor, exact tag and digest before bundling an artifact.
The archived `updater-release.json.sigstore.json` assets support older
bootstrap and self-update clients.

Publish Servitor before releasing dependent packages that pin its artifacts.
Use the signed canonical worker for new consumers. Follow
[the migration guide](docs/SERVITOR-MIGRATION.md) for existing workers,
Saturn registration continuity and historical compatibility assets.

Servitor resolves the repository through `repositories.servitor.url`.
Installed transition clients can fall back to `repositories.updater.url`.
Keep established Register grants usable during the transition. Use
`sudo servitor tui` for the current update workflow.
