using Microsoft.Data.Sqlite;

namespace Neptune.Core;

public sealed partial class NeptuneStateStore
{
    public async Task RetireWindowsMappingAsync(string id, string client, string nameKey, CancellationToken ct = default)
    {
        await using var db = new SqliteConnection(ConnectionString); await db.OpenAsync(ct); using var tx = db.BeginTransaction();
        using (var create = db.CreateCommand())
        {
            create.Transaction = tx; create.CommandText = """
                CREATE TABLE IF NOT EXISTS windows_mapping_retirements(
                  mapping_id TEXT PRIMARY KEY,client_id TEXT NOT NULL,name_key TEXT NOT NULL,retired_at TEXT NOT NULL);
                CREATE INDEX IF NOT EXISTS windows_mapping_retirements_name ON windows_mapping_retirements(client_id,name_key);
                """; await create.ExecuteNonQueryAsync(ct);
        }
        using (var capacity = db.CreateCommand())
        {
            capacity.Transaction = tx; capacity.CommandText = "SELECT COUNT(*) FROM (SELECT 1 FROM windows_mapping_retirements LIMIT 4097)";
            if (Convert.ToInt64(await capacity.ExecuteScalarAsync(ct)) >= 4096) throw new InvalidOperationException("Mapping retirement history requires explicit review before another removal.");
        }
        using var command = db.CreateCommand(); command.Transaction = tx; command.CommandText = """
            INSERT INTO windows_mapping_retirements(mapping_id,client_id,name_key,retired_at)
            SELECT mapping_id,client_instance_id,$name,$at FROM sync_mappings WHERE mapping_id=$id AND client_instance_id=$client;
            DELETE FROM sync_mappings WHERE mapping_id=$id AND client_instance_id=$client;
            """;
        command.Parameters.AddWithValue("$id", id); command.Parameters.AddWithValue("$client", client); command.Parameters.AddWithValue("$name", nameKey); command.Parameters.AddWithValue("$at", Clock.GetUtcNow().ToString("O"));
        await command.ExecuteNonQueryAsync(ct); await tx.CommitAsync(ct);
    }

    public async Task<bool> WasWindowsMappingNameRetiredAsync(string id, string client, string nameKey, CancellationToken ct = default)
    {
        await using var db = new SqliteConnection(ConnectionString); await db.OpenAsync(ct);
        using var exists = db.CreateCommand(); exists.CommandText = "SELECT 1 FROM sqlite_schema WHERE type='table' AND name='windows_mapping_retirements'";
        if (await exists.ExecuteScalarAsync(ct) is null) return false;
        using var command = db.CreateCommand(); command.CommandText = "SELECT 1 FROM windows_mapping_retirements WHERE client_id=$client AND name_key=$name AND mapping_id<>$id LIMIT 1";
        command.Parameters.AddWithValue("$id", id); command.Parameters.AddWithValue("$client", client); command.Parameters.AddWithValue("$name", nameKey);
        return await command.ExecuteScalarAsync(ct) is not null;
    }
}
