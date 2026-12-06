using Microsoft.Data.Sqlite;

namespace Neptune.Core;
public sealed partial class NeptuneStateStore
{
    private static async Task<LocalUsnRecord?> ReadAliasRenameHistory(SqliteConnection c,SqliteTransaction t,LocalParentReconciliation p,long usn,CancellationToken ct)
    {
        await using var q=SyncCommand(c,t,"SELECT u.payload,u.sha256,n.journal FROM local_coherence_unresolved u JOIN local_parent_reconcile_plans n ON n.coherence_id=u.coherence_id WHERE n.plan_id=$id AND u.usn=$usn");
        q.Parameters.AddWithValue("$id",p.PlanId);q.Parameters.AddWithValue("$usn",usn);await using var r=await q.ExecuteReaderAsync(ct);if(!await r.ReadAsync(ct))return null;
        var raw=(byte[])r.GetValue(0);if(ProjectionHash(raw)!=r.GetString(1))throw new InvalidDataException("Alias rename UNKNOWN history changed.");
        return ProjectionRecord(r.GetString(2),usn,p.StartUsn,raw);
    }

    private static async Task<bool> RequiresFullRootAliasRename(SqliteConnection c,SqliteTransaction t,LocalParentReconciliation p,LocalUsnRecord record,CancellationToken ct)
    {
        // Never complete a missing pair or infer an OLD from current names.
        // The prior pair is already complete; this is an actual later plain
        // OLD of a different link, whose names are absent in identity mode.
        if(p.Status!=LocalParentReconciliationStatus.Scanning||record.ReadMode!=LocalJournalReadMode.IdentityOnly||record.Usn>=p.StartUsn
            ||(record.Reason&0x80003300)!=0x1000||(record.FileAttributes&(0x10|0x400|0x1000|0x40000|0x400000))!=0)return false;
        string previousParent;long previousUsn;
        await using(var q=SyncCommand(c,t,"SELECT new_parent,last_usn FROM local_parent_reconcile_rename WHERE plan_id=$id AND major=$major AND wire=$wire AND state=2"))
        {
            q.Parameters.AddWithValue("$id",p.PlanId);q.Parameters.AddWithValue("$major",record.MajorVersion);q.Parameters.AddWithValue("$wire",record.FileIdHex);
            await using var r=await q.ExecuteReaderAsync(ct);if(!await r.ReadAsync(ct)||r.IsDBNull(0))return false;previousParent=r.GetString(0);previousUsn=r.GetInt64(1);
        }
        if(previousParent==record.ParentIdHex||previousUsn>=record.Usn)return false;
        if(await KnownParentCloseIdentity(c,t,p,record,ct)||await CoherenceNodeAsync(c,t,p.CoherenceId,record.MajorVersion,previousParent,ct,true)is not null)return false;
        if(record.MajorVersion==3)
        {
            await using var q=SyncCommand(c,t,ParentNativeIdentitySql("f.node_id"));q.Parameters.AddWithValue("$scope",p.ScopeId);q.Parameters.AddWithValue("$node",previousParent);
            if(await q.ExecuteScalarAsync(ct)is not null)return false;
        }
        var current=await ReadAliasRenameHistory(c,t,p,record.Usn,ct);var previous=await ReadAliasRenameHistory(c,t,p,previousUsn,ct);
        if(current!=record)throw new InvalidDataException("Actual alias OLD record is not retained exactly.");
        if(previous is null||previous.ReadMode!=LocalJournalReadMode.IdentityOnly||previous.MajorVersion!=record.MajorVersion||previous.FileIdHex!=record.FileIdHex
            ||previous.ParentIdHex!=previousParent||(previous.Reason&0x3300)!=0x2000)return false;
        // No historical Outside, baseline or deletion authority is assigned.
        // The caller must seed the actual root, verify every parent/alias and
        // hardlink absence at its new cut before this plan can install.
        return true;
    }
}
