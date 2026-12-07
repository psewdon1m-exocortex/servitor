using Microsoft.Data.Sqlite;

namespace Neptune.Core;

public sealed partial class NeptuneStateStore
{
    // Membership tables stay fixed while one apply transaction writes only
    // dirty, unresolved and disposition rows. Keep both hits and misses for
    // this page; never reuse them across transactions or reconciliation cuts.
    private sealed class CoherencePageNodes(
        SqliteConnection connection,
        SqliteTransaction transaction,
        string coherenceId,
        bool parentVersions,
        CoherenceParentLookup? parents)
    {
        private readonly Dictionary<(ushort Major, string Wire), CoherenceNode?> _nodes = [];

        public async ValueTask<CoherenceNode?> ReadAsync(ushort major, string wire, CancellationToken ct)
        {
            ct.ThrowIfCancellationRequested();
            var key = (major, wire);
            if (_nodes.TryGetValue(key, out var known)) return known;
            // The caller processes at most 256 records, each with two IDs.
            if (_nodes.Count >= 512) throw new InvalidOperationException("Coherence replay identity page exceeded.");
            var node = await CoherenceNodeAsync(connection, transaction, coherenceId, major, wire, ct, parentVersions, parents);
            _nodes.Add(key, node);
            return node;
        }
    }
}
