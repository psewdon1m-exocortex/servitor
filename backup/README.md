# Servitor backup worker

The worker and its core were imported from the published Neptune `neptune-v0.2.2` source, revision `b07364ed3f6f4edd2512e6b89852ec798f8010ed`. The project builds the native `servitor-backupd` executable without a sibling checkout. Its configuration, control protocol, SQLite journal format and credential references retain the existing Linux agent contract for in-place migration.

Run `dotnet publish src/Servitor.Backup.Worker/Servitor.Backup.Worker.csproj -c Release -r linux-x64 --self-contained true -p:PublishSingleFile=true` from this directory. Use `linux-arm64` for ARM64. The SDK version is pinned in `global.json`.
