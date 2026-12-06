using Microsoft.Data.Sqlite;

namespace Neptune.Core;

public sealed partial class NeptuneStateStore
{
    // One SeedParentFrontier writer page changes only pending frontier/rename
    // rows, not namespace nodes, cycle files or installed parent versions.
    // Keep exact hits and misses only for this transaction. Never retain the
    // page across a commit, native scan or activation of a parent version.
    private sealed class ParentSeedIdentities(
        SqliteConnection connection,
        SqliteTransaction transaction,
        string scope,
        string root,
        CoherencePageNodes nodes)
    {
        public string Root { get; } = root;
        private readonly Dictionary<(ushort Major,string Wire),(string Id,string Path,long Created)?> _parents=[];

        public ValueTask<CoherenceNode?> NodeAsync(ushort major,string wire,CancellationToken ct)
            =>nodes.ReadAsync(major,wire,ct);

        public async ValueTask<(string Id,string Path,long Created)?> ReadAsync(ushort major,string wire,CancellationToken ct)
        {
            ct.ThrowIfCancellationRequested();
            var key=(major,wire);
            if(_parents.TryGetValue(key,out var prior))return prior;
            // At most40 structural records: two parent candidates each plus
            // the root. This is a page bound, not a global namespace quota.
            if(_parents.Count>=128)throw new InvalidOperationException("Parent identity page exceeded.");
            var known=await nodes.ReadAsync(major,wire,ct);
            (string Id,string Path,long Created)? result=null;
            if(known is not null&&known.Kind==1)
            {
                if(known.Id==Root)result=(known.Id,"",known.Created);
                else
                {
                    await using var q=SyncCommand(connection,transaction,"SELECT path,created FROM local_cycle_files WHERE scope_id=$scope AND node_id=$node AND kind=1 AND phase<>2");
                    q.Parameters.AddWithValue("$scope",scope);q.Parameters.AddWithValue("$node",known.Id);
                    await using var reader=await q.ExecuteReaderAsync(ct);
                    if(await reader.ReadAsync(ct))result=(known.Id,reader.GetString(0),reader.GetInt64(1));
                }
            }
            _parents.Add(key,result);
            return result;
        }
    }
}
