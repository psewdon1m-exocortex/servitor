using Microsoft.Data.Sqlite;

namespace Neptune.Core;

// Adapts the existing native USN/coherence reader for a legacy DAV writer.
// It transfers dirty paths, never receipts, ABSENT, deletion authority, or a
// guarded-writer enrollment. Uncertainty requests a full audit explicitly.
public sealed class WindowsIncrementalChangeJournal : IAsyncDisposable
{
    private readonly WindowsLocalCoherenceCoordinator _coordinator;
    private readonly LocalSourceJournalSession _session;
    private readonly string _database;
    private readonly SemaphoreSlim _serial = new(1, 1);
    private string _coherence;
    private long _after = -1;
    private string _node = "";
    public bool Resumed { get; }
    private WindowsIncrementalChangeJournal(WindowsLocalCoherenceCoordinator coordinator, LocalSourceJournalSession session,
        string database, string coherence, bool resumed) => (_coordinator, _session, _database, _coherence, Resumed) = (coordinator, session, database, coherence, resumed);

    public static async Task<WindowsIncrementalChangeJournal> OpenAsync(string database, string profileId, SyncMapping mapping,
        CancellationToken ct = default, Func<bool, CancellationToken, Task>? subscriptionReady = null)
    {
        var store = new NeptuneStateStore(database); await store.InitializeAsync(ct);
        var saved = (await store.ListMappingsAsync(ct)).SingleOrDefault();
        if (saved is null) await store.AddMappingAsync(mapping with { Enabled = true }, ct);
        else if (saved.MappingId != mapping.MappingId || saved.ClientInstanceId != mapping.ClientInstanceId
            || !string.Equals(Path.GetFullPath(saved.LocalPath), Path.GetFullPath(mapping.LocalPath), StringComparison.OrdinalIgnoreCase))
            throw new InvalidDataException("Native scheduling evidence belongs to a different mapping.");
        var coordinator = await WindowsLocalCoherenceCoordinator.OpenWithModeAsync(mapping.LocalPath, LocalJournalReadMode.IdentityOnly, ct);
        LocalSourceJournalSession? session = null;
        try
        {
            var proof = coordinator.RootProof; var bounds = await coordinator.QueryJournalAsync(ct);
            var binding = new LocalSourceBinding(profileId, mapping.ClientInstanceId, mapping.MappingId, Path.GetFullPath(mapping.LocalPath),
                proof.VolumeGuid, proof.Handle.LegacyVolumeSerial.ToString("x8"), "NTFS", proof.Handle.FileId128, proof.Handle.CreationTime, 1,
                "legacy-change-reader-v1", "windows-raw-nfc-v1");
            session = await store.OpenLocalJournalSessionAsync(binding, bounds, bounds.NextUsn,
                new(MaximumDatabaseBytes: 1024L * 1024 * 1024), LocalJournalReadMode.IdentityOnly, ct);
            var prior = await session.ResumeReadOnlyCoherenceAsync(ct);
            if (subscriptionReady is not null) await subscriptionReady(prior is not null, ct);
            var id = prior ?? (await coordinator.BuildAnchorAsync(session, cancellationToken: ct)).CoherenceId;
            var result = new WindowsIncrementalChangeJournal(coordinator, session, database, id, prior is not null);
            await result.OpenCheckpointAsync(ct); return result;
        }
        catch { if (session is not null) await session.DisposeAsync(); await coordinator.DisposeAsync(); throw; }
    }

    private SqliteConnection Connection() => new(new SqliteConnectionStringBuilder { DataSource = NeptuneStateStore.NativeDatabasePath(_database),
        Cache = SqliteCacheMode.Private, Pooling = false }.ToString());
    private async Task OpenCheckpointAsync(CancellationToken ct)
    {
        await using var db = Connection(); await db.OpenAsync(ct);
        using var command = db.CreateCommand(); command.CommandText = """
            CREATE TABLE IF NOT EXISTS incremental_reader_checkpoint(singleton INTEGER PRIMARY KEY CHECK(singleton=1),coherence TEXT NOT NULL,after_usn INTEGER NOT NULL,after_node TEXT NOT NULL);
            SELECT coherence,after_usn,after_node FROM incremental_reader_checkpoint WHERE singleton=1
            """;
        await using var reader = await command.ExecuteReaderAsync(ct);
        if (await reader.ReadAsync(ct) && reader.GetString(0) == _coherence) { _after = reader.GetInt64(1); _node = reader.GetString(2); }
    }

    public async Task<bool> TransferAsync(Func<IReadOnlyList<string>, CancellationToken, Task<bool>> persistPaths, CancellationToken ct = default)
    {
        await _serial.WaitAsync(ct);
        try
        {
            var current = await _coordinator.ObserveAndRetireChangesAsync(_session, _coherence, ct);
            if (current.Status != LocalCoherenceStatus.Anchored || current.Unresolved != 0) return false;
            while (true)
            {
                var page = await _session.ReadChangedPathsAsync(_coherence, _after, _node, ct);
                if (page.Count == 0) return true;
                if (page.Any(value => value.Directory || value.Path.Length == 0)) return false;
                if (!await persistPaths(page.Select(value => value.Path).ToArray(), ct)) return false;
                // Queue commit precedes this checkpoint. A crash can only
                // replay a path; it cannot lose a transferred observation.
                var last = page[^1];
                await using var db = Connection(); await db.OpenAsync(ct);
                using var command = db.CreateCommand(); command.CommandText = "INSERT OR REPLACE INTO incremental_reader_checkpoint VALUES(1,$id,$after,$node)";
                command.Parameters.AddWithValue("$id", _coherence); command.Parameters.AddWithValue("$after", last.LastUsn); command.Parameters.AddWithValue("$node", last.NodeId);
                await command.ExecuteNonQueryAsync(ct); _after = last.LastUsn; _node = last.NodeId;
            }
        }
        finally { _serial.Release(); }
    }

    public async ValueTask DisposeAsync()
    {
        await _serial.WaitAsync();
        try { await _session.DisposeAsync(); await _coordinator.DisposeAsync(); }
        finally { _serial.Release(); }
    }
}
