using Microsoft.Data.Sqlite;

namespace Neptune.Core;

public sealed record IncrementalPathWork(string MappingId, long Generation, string Path, long Revision, bool Audit);
public sealed record IncrementalRootWork(string MappingId, long Generation, bool Enabled, bool AuditRequired,
    bool AuditBuilding, long AuditEpoch, long AuditDueMilliseconds, long Pending, string? BlockReason = null);

// A single dispatcher owns the OS lock for its entire lifetime. There is no
// age/PID based lease takeover. Peek + exact revision acknowledgement makes a
// crash replayable and prevents an old completion swallowing a newer event.
// This database is scheduling evidence, never a remote receipt or byte seal.
public sealed class IncrementalSyncQueue : IAsyncDisposable
{
    private readonly SqliteConnection _db;
    private readonly FileStream _owner;
    private readonly SemaphoreSlim _serial = new(1, 1);
    private readonly TimeProvider _clock;
    private bool _disposed;
    public const int MaximumPaths = 200_000;
    public const long MaximumPathBytes = 64L * 1024 * 1024;
    private IncrementalSyncQueue(SqliteConnection db, FileStream owner, TimeProvider clock) => (_db, _owner, _clock) = (db, owner, clock);

    public static async Task<IncrementalSyncQueue> OpenAsync(string path, TimeProvider? clock = null, CancellationToken ct = default)
    {
        Directory.CreateDirectory(Path.GetDirectoryName(Path.GetFullPath(path))!);
        var owner = new FileStream(path + ".owner", FileMode.OpenOrCreate, FileAccess.ReadWrite, FileShare.None);
        var db = new SqliteConnection(new SqliteConnectionStringBuilder { DataSource = NeptuneStateStore.NativeDatabasePath(path),
            Cache = SqliteCacheMode.Private, Pooling = false, DefaultTimeout = 30 }.ToString());
        try
        {
            await db.OpenAsync(ct);
            var tables = new HashSet<string>(StringComparer.Ordinal);
            using (var names = db.CreateCommand())
            {
                names.CommandText = "SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%' LIMIT 6";
                await using var reader = await names.ExecuteReaderAsync(ct);
                while (await reader.ReadAsync(ct)) tables.Add(reader.GetString(0));
            }
            if (tables.Count != 0)
            {
                if (!tables.SetEquals(new[] { "incremental_format", "incremental_roots", "incremental_paths", "incremental_audit_members" }))
                    throw new InvalidDataException("Unknown or incomplete incremental queue format; retained evidence was not changed.");
                using var version = db.CreateCommand(); version.CommandText = "SELECT version FROM incremental_format LIMIT 2";
                await using var reader = await version.ExecuteReaderAsync(ct);
                if (!await reader.ReadAsync(ct) || reader.GetInt64(0) != 1 || await reader.ReadAsync(ct))
                    throw new InvalidDataException("Unsupported incremental queue version; retained evidence was not changed.");
            }
            using (var options = db.CreateCommand())
            {
                options.CommandText = "PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA foreign_keys=ON;";
                await options.ExecuteNonQueryAsync(ct);
            }
            using var tx = db.BeginTransaction();
            using var command = db.CreateCommand();
            command.Transaction = tx;
            command.CommandText = """
                CREATE TABLE IF NOT EXISTS incremental_format(version INTEGER PRIMARY KEY CHECK(version=1));
                INSERT OR IGNORE INTO incremental_format VALUES(1);
                CREATE TABLE IF NOT EXISTS incremental_roots(
                  mapping TEXT PRIMARY KEY, fingerprint TEXT NOT NULL, generation INTEGER NOT NULL,
                  enabled INTEGER NOT NULL, sequence INTEGER NOT NULL DEFAULT 0,
                  audit_required INTEGER NOT NULL DEFAULT 1, audit_building INTEGER NOT NULL DEFAULT 0,
                  audit_epoch INTEGER NOT NULL DEFAULT 0, audit_due INTEGER NOT NULL DEFAULT 0,
                  served INTEGER NOT NULL DEFAULT 0, error TEXT);
                CREATE TABLE IF NOT EXISTS incremental_paths(
                  mapping TEXT NOT NULL REFERENCES incremental_roots(mapping), path TEXT NOT NULL,
                  revision INTEGER NOT NULL, audit INTEGER NOT NULL, due INTEGER NOT NULL,
                  PRIMARY KEY(mapping,path));
                CREATE INDEX IF NOT EXISTS incremental_paths_ready ON incremental_paths(audit,due,mapping,revision);
                CREATE INDEX IF NOT EXISTS incremental_paths_due ON incremental_paths(due,mapping);
                CREATE TABLE IF NOT EXISTS incremental_audit_members(
                  mapping TEXT NOT NULL REFERENCES incremental_roots(mapping), epoch INTEGER NOT NULL,
                  path TEXT NOT NULL, directory INTEGER NOT NULL, PRIMARY KEY(mapping,path));
                """;
            await command.ExecuteNonQueryAsync(ct);
            await tx.CommitAsync(ct);
            return new(db, owner, clock ?? TimeProvider.System);
        }
        catch { await db.DisposeAsync(); await owner.DisposeAsync(); throw; }
    }

    private SqliteCommand Command(SqliteTransaction? transaction, string sql, params (string, object)[] parameters)
    {
        var command = _db.CreateCommand(); command.Transaction = transaction; command.CommandText = sql;
        foreach (var (key, value) in parameters) command.Parameters.AddWithValue(key, value);
        return command;
    }
    private long Now => _clock.GetUtcNow().ToUnixTimeMilliseconds();
    private async Task<T> Serial<T>(Func<Task<T>> action, CancellationToken ct)
    {
        await _serial.WaitAsync(ct);
        try { ObjectDisposedException.ThrowIf(_disposed, this); return await action(); }
        finally { _serial.Release(); }
    }
    private static void Validate(string path)
    {
        if (path.Length > 4096 || path.Contains('\\') || path.Any(char.IsControl)
            || path.Length > 0 && path.Split('/').Any(part => part.Length == 0 || part is "." or ".."))
            throw new ArgumentException("A bounded relative path is required.");
    }

    // Call before any dispatch, also after restart. Missing roots become
    // tombstones; their generations cannot accidentally admit a captured list.
    public Task<bool> ConfigureAsync(IReadOnlyDictionary<string, (string Fingerprint, bool Enabled)> roots, CancellationToken ct = default)
        => Serial(async () =>
        {
            if (roots.Count > 256) throw new InvalidOperationException("Incremental mapping capacity exceeded.");
            using var tx = _db.BeginTransaction();
            var existing = new Dictionary<string, (string Fingerprint, bool Enabled)>(StringComparer.Ordinal);
            using (var read = Command(tx, "SELECT mapping,fingerprint,enabled FROM incremental_roots"))
            await using (var reader = await read.ExecuteReaderAsync(ct))
                while (await reader.ReadAsync(ct)) existing.Add(reader.GetString(0), (reader.GetString(1), reader.GetBoolean(2)));
            if (existing.Keys.Union(roots.Keys, StringComparer.Ordinal).Count() > 4096)
                throw new InvalidOperationException("Retained mapping generation capacity exceeded; explicit scheduler-history retirement is required.");
            foreach (var id in existing.Keys.Union(roots.Keys, StringComparer.Ordinal))
            {
                (string Fingerprint, bool Enabled) desired = roots.GetValueOrDefault(id, (existing.GetValueOrDefault(id).Fingerprint ?? "retired", false));
                if (existing.TryGetValue(id, out var prior) && prior == desired) continue;
                using var set = Command(tx, """
                    INSERT INTO incremental_roots(mapping,fingerprint,generation,enabled) VALUES($id,$fingerprint,1,$enabled)
                    ON CONFLICT(mapping) DO UPDATE SET fingerprint=$fingerprint,generation=generation+1,enabled=$enabled,
                      audit_required=1,audit_building=0,audit_due=0,error=NULL;
                    DELETE FROM incremental_paths WHERE mapping=$id;
                    DELETE FROM incremental_audit_members WHERE mapping=$id;
                    """, ("$id", id), ("$fingerprint", desired.Fingerprint), ("$enabled", desired.Enabled ? 1 : 0));
                await set.ExecuteNonQueryAsync(ct);
            }
            await tx.CommitAsync(ct); return true;
        }, ct);

    public Task<IReadOnlyList<IncrementalRootWork>> RootsAsync(CancellationToken ct = default) => Serial<IReadOnlyList<IncrementalRootWork>>(async () =>
    {
        var roots = new List<IncrementalRootWork>();
        using var command = Command(null, """
            SELECT mapping,generation,enabled,audit_required,audit_building,audit_epoch,audit_due,
              (SELECT COUNT(*) FROM incremental_paths p WHERE p.mapping=r.mapping),error
            FROM incremental_roots r ORDER BY served,mapping
            """);
        await using var reader = await command.ExecuteReaderAsync(ct);
        while (await reader.ReadAsync(ct)) roots.Add(new(reader.GetString(0), reader.GetInt64(1), reader.GetBoolean(2),
            reader.GetBoolean(3), reader.GetBoolean(4), reader.GetInt64(5), reader.GetInt64(6), reader.GetInt64(7), reader.IsDBNull(8) ? null : reader.GetString(8)));
        return roots;
    }, ct);

    public Task<bool> EnqueueAsync(string id, long generation, IReadOnlyList<string> paths, bool audit = false, CancellationToken ct = default)
        => Serial(async () =>
        {
            if (paths.Count > 500) throw new ArgumentOutOfRangeException(nameof(paths));
            foreach (var path in paths) Validate(path);
            using var tx = _db.BeginTransaction();
            using var root = Command(tx, "SELECT sequence FROM incremental_roots WHERE mapping=$id AND generation=$generation AND enabled=1", ("$id", id), ("$generation", generation));
            if (await root.ExecuteScalarAsync(ct) is not long sequence) return false;
            using var occupancy = Command(tx, "SELECT COUNT(*),COALESCE(SUM(length(CAST(path AS BLOB))+128),0) FROM incremental_paths");
            long count, bytes;
            await using (var reader = await occupancy.ExecuteReaderAsync(ct)) { await reader.ReadAsync(ct); count = reader.GetInt64(0); bytes = reader.GetInt64(1); }
            // Reserve the whole bounded page, conservatively counting duplicates.
            // Overflow never looks clean: a retained audit obligation owns it.
            if (count + paths.Count > MaximumPaths || bytes + paths.Sum(path => System.Text.Encoding.UTF8.GetByteCount(path) + 128L) > MaximumPathBytes)
            {
                using var gap = Command(tx, "UPDATE incremental_roots SET audit_required=1,audit_due=0,error=CASE WHEN error='RecoveryRequired' THEN error ELSE 'PathCapacity' END WHERE mapping=$id", ("$id", id));
                await gap.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return false;
            }
            foreach (var path in paths)
            {
                sequence = checked(sequence + 1);
                using var insert = Command(tx, """
                    INSERT INTO incremental_paths VALUES($id,$path,$revision,$audit,$due)
                    ON CONFLICT(mapping,path) DO UPDATE SET revision=$revision,audit=MIN(audit,$audit),due=MIN(due,$due)
                    """, ("$id", id), ("$path", path), ("$revision", sequence), ("$audit", audit ? 1 : 0), ("$due", Now));
                await insert.ExecuteNonQueryAsync(ct);
            }
            using var advance = Command(tx, "UPDATE incremental_roots SET sequence=$sequence WHERE mapping=$id", ("$sequence", sequence), ("$id", id));
            await advance.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return true;
        }, ct);

    public Task<IReadOnlyList<IncrementalPathWork>> PeekAsync(bool auditTurn = false, int limit = 128, CancellationToken ct = default,
        bool? auditKind = null, IReadOnlyList<(string MappingId, string Path)>? excluded = null)
        => Serial<IReadOnlyList<IncrementalPathWork>>(async () =>
        {
            if (limit is < 1 or > 500) throw new ArgumentOutOfRangeException(nameof(limit));
            var result = new List<IncrementalPathWork>();
            if (excluded?.Count > 500) throw new ArgumentOutOfRangeException(nameof(excluded));
            var condition = auditKind is null ? "" : " AND p.audit=" + (auditKind.Value ? "1" : "0");
            var extra = new List<(string, object)>();
            if (excluded is { Count: > 0 })
            {
                condition += " AND NOT (" + string.Join(" OR ", excluded.Select((_, index) => $"(p.mapping=$excludeId{index} AND p.path=$excludePath{index})")) + ")";
                for (var index = 0; index < excluded.Count; index++)
                { extra.Add(("$excludeId" + index, excluded[index].MappingId)); extra.Add(("$excludePath" + index, excluded[index].Path)); }
            }
            using var tx = _db.BeginTransaction();
            string id; bool audit;
            using (var next = Command(tx, $"""
                SELECT p.mapping,p.audit FROM incremental_paths p JOIN incremental_roots r ON r.mapping=p.mapping
                WHERE r.enabled=1 AND COALESCE(r.error,'')<>'RecoveryRequired' AND p.due<=$now {condition}
                ORDER BY {(auditTurn ? "p.audit DESC" : "p.audit")},r.served,p.revision LIMIT 1
                """, new[] { ("$now", (object)Now) }.Concat(extra).ToArray()))
            await using (var reader = await next.ExecuteReaderAsync(ct))
            { if (!await reader.ReadAsync(ct)) return result; id = reader.GetString(0); audit = reader.GetBoolean(1); }
            using (var query = Command(tx, $"""
                SELECT r.generation,p.path,p.revision FROM incremental_paths p JOIN incremental_roots r ON r.mapping=p.mapping
                WHERE p.mapping=$id AND p.audit=$audit AND p.due<=$now {condition} ORDER BY p.revision LIMIT $limit
                """, new[] { ("$id", (object)id), ("$audit", audit ? 1 : 0), ("$now", Now), ("$limit", limit) }.Concat(extra).ToArray()))
            await using (var reader = await query.ExecuteReaderAsync(ct))
                while (await reader.ReadAsync(ct)) result.Add(new(id, reader.GetInt64(0), reader.GetString(1), reader.GetInt64(2), audit));
            using var served = Command(tx, "UPDATE incremental_roots SET served=(SELECT COALESCE(MAX(served),0)+1 FROM incremental_roots) WHERE mapping=$id", ("$id", id));
            await served.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return result;
        }, ct);

    public Task<bool> AcknowledgeAsync(IncrementalPathWork item, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, """
            DELETE FROM incremental_paths WHERE mapping=$id AND path=$path AND revision=$revision
            AND EXISTS(SELECT 1 FROM incremental_roots WHERE mapping=$id AND generation=$generation AND enabled=1)
            """, ("$id", item.MappingId), ("$path", item.Path), ("$revision", item.Revision), ("$generation", item.Generation));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<IReadOnlyList<bool>> AcknowledgeBatchAsync(IReadOnlyList<IncrementalPathWork> items, CancellationToken ct = default)
        => Serial<IReadOnlyList<bool>>(async () =>
        {
            if (items.Count > 500) throw new ArgumentOutOfRangeException(nameof(items));
            var result = new bool[items.Count]; if (items.Count == 0) return result;
            using var tx = _db.BeginTransaction();
            using var command = Command(tx, """
                DELETE FROM incremental_paths WHERE mapping=$id AND path=$path AND revision=$revision
                AND EXISTS(SELECT 1 FROM incremental_roots WHERE mapping=$id AND generation=$generation AND enabled=1)
                """);
            var id = command.Parameters.Add("$id", SqliteType.Text); var path = command.Parameters.Add("$path", SqliteType.Text);
            var revision = command.Parameters.Add("$revision", SqliteType.Integer); var generation = command.Parameters.Add("$generation", SqliteType.Integer);
            for (var index = 0; index < items.Count; index++)
            {
                var item = items[index]; id.Value = item.MappingId; path.Value = item.Path; revision.Value = item.Revision; generation.Value = item.Generation;
                result[index] = await command.ExecuteNonQueryAsync(ct) == 1;
            }
            await tx.CommitAsync(ct); return result;
        }, ct);

    public Task<bool> DeferAsync(IncrementalPathWork item, TimeSpan delay, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_paths SET due=$due WHERE mapping=$id AND path=$path AND revision=$revision", ("$due", checked(Now + (long)delay.TotalMilliseconds)), ("$id", item.MappingId), ("$path", item.Path), ("$revision", item.Revision));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> RequireAuditAsync(string id, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_roots SET audit_required=1,audit_due=0 WHERE mapping=$id", ("$id", id));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> RequireOriginalRecoveryAsync(string id, long generation, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_roots SET error='RecoveryRequired',audit_required=1 WHERE mapping=$id AND generation=$generation AND enabled=1", ("$id", id), ("$generation", generation));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> DisableAsync(string id, CancellationToken ct = default) => Serial(async () =>
    {
        using var tx = _db.BeginTransaction();
        using var command = Command(tx, """
            UPDATE incremental_roots SET enabled=0,generation=generation+1,audit_required=1 WHERE mapping=$id AND enabled=1;
            DELETE FROM incremental_paths WHERE mapping=$id;
            DELETE FROM incremental_audit_members WHERE mapping=$id;
            """, ("$id", id));
        // These are scheduling hints only. The root tombstone and monotonic
        // sequence stay; remote UNKNOWN originals/checkpoints live separately.
        var changed = await command.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return changed > 0;
    }, ct);

    public Task<long> BeginAuditAsync(string id, long generation, CancellationToken ct = default) => Serial(async () =>
    {
        using var tx = _db.BeginTransaction();
        using var command = Command(tx, """
            UPDATE incremental_roots SET audit_building=1,audit_required=0,audit_due=0,audit_epoch=ABS(audit_epoch)+1
            WHERE mapping=$id AND generation=$generation AND enabled=1 RETURNING audit_epoch
            """, ("$id", id), ("$generation", generation));
        if (await command.ExecuteScalarAsync(ct) is not long epoch) throw new InvalidOperationException("Audit root generation changed.");
        using var clear = Command(tx, "DELETE FROM incremental_audit_members WHERE mapping=$id", ("$id", id));
        await clear.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return epoch;
    }, ct);

    public Task<bool> SaveAuditMembersAsync(string id, long generation, long epoch, IReadOnlyList<(string Path, bool Directory)> paths, CancellationToken ct = default)
        => Serial(async () =>
        {
            if (paths.Count > 500) throw new ArgumentOutOfRangeException(nameof(paths));
            using var tx = _db.BeginTransaction();
            using var current = Command(tx, "SELECT 1 FROM incremental_roots WHERE mapping=$id AND generation=$generation AND audit_epoch=$epoch AND audit_building=1 AND enabled=1", ("$id", id), ("$generation", generation), ("$epoch", epoch));
            if (await current.ExecuteScalarAsync(ct) is null) return false;
            using var capacity = Command(tx, "SELECT COUNT(*),COALESCE(SUM(length(CAST(path AS BLOB))),0) FROM incremental_audit_members");
            await using (var reader = await capacity.ExecuteReaderAsync(ct))
            {
                await reader.ReadAsync(ct);
                if (reader.GetInt64(0) + paths.Count > MaximumPaths || reader.GetInt64(1) + paths.Sum(item => (long)System.Text.Encoding.UTF8.GetByteCount(item.Path)) > MaximumPathBytes)
                    throw new IOException("Concurrent audit inventory capacity reached; existing scheduling evidence is retained.");
            }
            foreach (var (path, directory) in paths)
            {
                Validate(path);
                using var insert = Command(tx, "INSERT OR REPLACE INTO incremental_audit_members VALUES($id,$epoch,$path,$directory)", ("$id", id), ("$epoch", epoch), ("$path", path), ("$directory", directory ? 1 : 0));
                await insert.ExecuteNonQueryAsync(ct);
            }
            await tx.CommitAsync(ct); return true;
        }, ct);

    public Task<bool> FinishAuditBuildAsync(string id, long generation, long epoch, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_roots SET audit_building=0 WHERE mapping=$id AND generation=$generation AND audit_epoch=$epoch AND enabled=1", ("$id", id), ("$generation", generation), ("$epoch", epoch));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> FailAuditBuildAsync(string id, long generation, TimeSpan delay, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_roots SET audit_building=0,audit_required=1,audit_due=$due,error='AuditSourceUnavailable' WHERE mapping=$id AND generation=$generation AND enabled=1", ("$due", checked(Now + (long)delay.TotalMilliseconds)), ("$id", id), ("$generation", generation));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> DeferAuditAsync(string id, long generation, long epoch, TimeSpan delay, CancellationToken ct = default) => Serial(async () =>
    {
        using var command = Command(null, "UPDATE incremental_roots SET audit_due=$due WHERE mapping=$id AND generation=$generation AND audit_epoch=$epoch AND enabled=1", ("$due", checked(Now + (long)delay.TotalMilliseconds)), ("$id", id), ("$generation", generation), ("$epoch", epoch));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<long?> NextDueAsync(CancellationToken ct = default) => Serial<long?>(async () =>
    {
        using var command = Command(null, """
            SELECT MIN(due) FROM (
              SELECT p.due FROM incremental_paths p JOIN incremental_roots r ON r.mapping=p.mapping WHERE r.enabled=1 AND COALESCE(r.error,'')<>'RecoveryRequired'
              UNION ALL
              SELECT r.audit_due FROM incremental_roots r WHERE r.enabled=1 AND r.audit_building=0 AND COALESCE(r.error,'')<>'RecoveryRequired'
                AND NOT EXISTS(SELECT 1 FROM incremental_paths p WHERE p.mapping=r.mapping)
            )
            """);
        return await command.ExecuteScalarAsync(ct) is long due ? due : null;
    }, ct);

    public Task<bool> SetPeriodicAuditDueAsync(string id, long generation, long due, CancellationToken ct = default) => Serial(async () =>
    {
        ArgumentOutOfRangeException.ThrowIfNegative(due);
        using var command = Command(null, "UPDATE incremental_roots SET audit_due=$due WHERE mapping=$id AND generation=$generation AND enabled=1 AND audit_epoch<0 AND audit_building=0 AND audit_required=0 AND COALESCE(error,'')<>'RecoveryRequired'",
            ("$id", id), ("$generation", generation), ("$due", due));
        return await command.ExecuteNonQueryAsync(ct) == 1;
    }, ct);

    public Task<bool> CompleteAuditAsync(string id, long generation, long epoch, TimeSpan? interval, CancellationToken ct = default) => Serial(async () =>
    {
        using var tx = _db.BeginTransaction();
        using var command = Command(tx, """
            UPDATE incremental_roots SET audit_epoch=-audit_epoch,audit_due=$due,error=NULL
            WHERE mapping=$id AND generation=$generation AND audit_epoch=$epoch AND audit_building=0
              AND audit_required=0 AND enabled=1 AND NOT EXISTS(SELECT 1 FROM incremental_paths WHERE mapping=$id)
            """, ("$id", id), ("$generation", generation), ("$epoch", epoch), ("$due", interval is { } period ? checked(Now + (long)period.TotalMilliseconds) : long.MaxValue));
        var completed = await command.ExecuteNonQueryAsync(ct) == 1;
        if (completed)
        {
            using var clear = Command(tx, "DELETE FROM incremental_audit_members WHERE mapping=$id AND epoch=$epoch", ("$id", id), ("$epoch", epoch));
            await clear.ExecuteNonQueryAsync(ct);
        }
        await tx.CommitAsync(ct); return completed;
    }, ct);

    public Task<IReadOnlyList<(string Path, bool Directory)>> ReadAuditMembersAsync(string id, long epoch, string after = "", CancellationToken ct = default)
        => Serial<IReadOnlyList<(string, bool)>>(async () =>
        {
            var result = new List<(string, bool)>();
            using var command = Command(null, "SELECT path,directory FROM incremental_audit_members WHERE mapping=$id AND epoch=$epoch AND path>$after ORDER BY path LIMIT 500", ("$id", id), ("$epoch", epoch), ("$after", after));
            await using var reader = await command.ExecuteReaderAsync(ct);
            while (await reader.ReadAsync(ct)) result.Add((reader.GetString(0), reader.GetBoolean(1)));
            return result;
        }, ct);

    public async ValueTask DisposeAsync()
    {
        await _serial.WaitAsync();
        try { if (_disposed) return; _disposed = true; await _db.DisposeAsync(); await _owner.DisposeAsync(); }
        finally { _serial.Release(); }
    }
}
