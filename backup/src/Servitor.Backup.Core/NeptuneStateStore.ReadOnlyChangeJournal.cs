using Microsoft.Data.Sqlite;

namespace Neptune.Core;

public sealed record LocalChangedPath(string Path, string NodeId, long LastUsn, bool Directory);

public sealed partial class NeptuneStateStore
{
    // Explicit read-only consumer recovery. A writer cycle can never transfer
    // its authority through this API. The subscription's lifetime OS lock and
    // owner token already fence the previous process; native Observe validates
    // the held root identity and retained journal before any fast-path decision.
    internal async Task<string?> ResumeReadOnlyCoherence(string root, string owner, CancellationToken ct)
    {
        if (await PreflightCoherenceAsync(ct) == 0) return null;
        await using var db = await OpenCoherenceAsync(ct);
        using var tx = db.BeginTransaction();
        var source = await ReadLocalStateAsync(db, tx, root, owner, ct);
        if (!source.Cursor.Valid) return null;
        using var active = SyncCommand(db, tx, "SELECT coherence_id FROM local_coherence_active WHERE root_key=$root");
        active.Parameters.AddWithValue("$root", root);
        if (await active.ExecuteScalarAsync(ct) is not string id) return null;
        var row = await ReadCoherenceAsync(db, tx, id, ct);
        if (row.State.Status != LocalCoherenceStatus.Anchored || row.State.JournalId != source.Cursor.JournalIdHex
            || row.State.LegacyRevision != source.LegacyRevision || source.LegacyRevision != await LocalRevisionAsync(db, tx, ct)
            || row.State.GapEpoch != source.GapEpoch) return null;
        if (await PreflightCycleAsync(ct) != 0)
        {
            using var pin = SyncCommand(db, tx, "SELECT 1 FROM local_cycle_scopes LIMIT 1");
            if (await pin.ExecuteScalarAsync(ct) is not null) throw new InvalidOperationException("A writer's retained cycle cannot be resumed by a read-only change consumer.");
        }
        using var update = SyncCommand(db, tx, "UPDATE local_coherence_roots SET owner_epoch=$epoch WHERE coherence_id=$id");
        update.Parameters.AddWithValue("$epoch", source.Cursor.OwnerEpoch); update.Parameters.AddWithValue("$id", id);
        await update.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct); return id;
    }

    internal async Task<IReadOnlyList<LocalChangedPath>> ReadChangedPaths(string root, string owner, string id, long afterUsn, string afterNode, CancellationToken ct)
    {
        await using var db = await OpenCoherenceAsync(ct);
        using var tx = db.BeginTransaction(deferred: true);
        var row = await RequireCoherenceAsync(db, tx, root, owner, id, false, ct);
        if (row.State.Status != LocalCoherenceStatus.Anchored) throw new LocalSourceGapException("ReadOnlyNamespaceUncertain", "Changed paths require a qualified native namespace.");
        if (afterUsn < -1 || afterUsn > row.State.AppliedUsn || afterUsn == -1 && afterNode.Length != 0
            || afterUsn >= 0 && (afterNode.Length != 32 || afterNode.Any(c => !char.IsAsciiHexDigitLower(c))))
            throw new InvalidDataException("Retained read-only transfer cursor is outside the observed journal boundary; evidence was preserved.");
        var ns = await ReadNamespaceAsync(db, tx, row.State.CandidateId, ct);
        var nodes = new List<(string Node, long Usn, bool Directory)>();
        using (var query = SyncCommand(db, tx, "SELECT node_id,last_usn,kind FROM local_coherence_dirty WHERE coherence_id=$id AND (last_usn>$after OR last_usn=$after AND node_id>$node) ORDER BY last_usn,node_id LIMIT 128"))
        {
            query.Parameters.AddWithValue("$id", id); query.Parameters.AddWithValue("$after", afterUsn); query.Parameters.AddWithValue("$node", afterNode);
            await using var reader = await query.ExecuteReaderAsync(ct);
            while (await reader.ReadAsync(ct)) nodes.Add((reader.GetString(0), reader.GetInt64(1), reader.GetInt32(2) == 1));
        }
        var paths = new List<LocalChangedPath>(nodes.Count);
        foreach (var node in nodes)
        {
            var parts = new List<string>(); var cursor = node.Node; var seen = new HashSet<string>(StringComparer.Ordinal);
            while (cursor != ns.State.RootFileId128)
            {
                if (parts.Count >= 128 || !seen.Add(cursor)) throw new InvalidDataException("Read-only namespace ancestry is cyclic or too deep.");
                using var query = SyncCommand(db, tx, "SELECT parent_id,name,excluded FROM local_namespace_entries WHERE candidate_id=$candidate AND node_id=$node");
                query.Parameters.AddWithValue("$candidate", row.State.CandidateId); query.Parameters.AddWithValue("$node", cursor);
                await using var reader = await query.ExecuteReaderAsync(ct);
                if (!await reader.ReadAsync(ct) || reader.GetBoolean(2)) throw new InvalidDataException("Changed node has no eligible anchored path.");
                cursor = reader.GetString(0); parts.Add(reader.GetString(1));
                if (await reader.ReadAsync(ct)) throw new InvalidDataException("Ambiguous hardlink path requires namespace reconciliation.");
            }
            parts.Reverse(); var path = string.Join('/', parts);
            if (path.Length > 4096) throw new InvalidDataException("Changed path exceeds its fixed bound.");
            paths.Add(new(path, node.Node, node.Usn, node.Directory));
        }
        return paths;
    }
}

public sealed partial class LocalSourceJournalSession
{
    internal Task<string?> ResumeReadOnlyCoherenceAsync(CancellationToken ct) => SerialAsync(() => _store.ResumeReadOnlyCoherence(_root, _owner, ct), ct);
    internal Task<IReadOnlyList<LocalChangedPath>> ReadChangedPathsAsync(string id, long afterUsn, string afterNode, CancellationToken ct)
        => SerialAsync(() => _store.ReadChangedPaths(_root, _owner, id, afterUsn, afterNode, ct), ct);
}
