using System.Security.Cryptography;
using System.Text;
using System.Text.Json;

namespace Neptune.Core;

// Windows legacy fallback retains the exact bytes and CAS precondition through
// disconnect/restart. This is a bounded spool, not a replacement guarded engine.
internal sealed class RetainedLegacyUpload : IAsyncDisposable
{
    private const long Quota = 8L * 1024 * 1024 * 1024;
    private const int MaximumEntries = 512;
    internal sealed record Record(string Schema, string Scope, string Target, string Hash, long Size, bool HasPrecondition, string? Etag, string? Owner = null);
    private Record _record;
    private readonly string _manifest, _bytes;
    private readonly FileStream _owner;
    internal FileStream Content { get; }
    internal string Sha256 => _record.Hash;
    internal bool HasPrecondition => _record.HasPrecondition;
    internal string? Etag => _record.Etag;
    private RetainedLegacyUpload(Record record, string manifest, string bytes, FileStream content, FileStream owner)
    { _record = record; _manifest = manifest; _bytes = bytes; Content = content; _owner = owner; }

    internal static async Task<RetainedLegacyUpload> OpenAsync(string directory, string scope, Uri target, string source, string? expectedHash, CancellationToken ct, string? expectedOwner = null)
    {
        if (expectedOwner is not null && (expectedOwner.Length != 64 || expectedOwner.Any(c => !char.IsAsciiHexDigitLower(c))))
            throw new ArgumentException("A bounded owner fingerprint is required.", nameof(expectedOwner));
        Plain(directory); Directory.CreateDirectory(directory); Plain(directory);
        var key = Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes(scope + "\n" + target.AbsoluteUri)));
        var owner = await EntryLockAsync(directory, key, ct);
        FileStream? input = null;
        try
        {
            var manifest = Path.Combine(directory, key + ".json"); var bytes = Path.Combine(directory, key + ".bin");
            Plain(manifest); Plain(bytes);
            Record record;
            if (File.Exists(manifest)) record = Read(manifest);
            else
            {
                // Reserve inventory/capacity only while sealing a new original.
                // Different retained targets can perform network I/O together;
                // the per-target OS lock still serializes recovery of one key.
                await using var admission = await LockAsync(Path.Combine(directory, "owner.lock"), ct);
                if (File.Exists(bytes)) throw new InvalidDataException("Unresolved legacy spool requires review; original bytes retained.");
                var entries = Directory.EnumerateFiles(directory, "*.bin").Take(MaximumEntries + 1).ToArray();
                var size = new FileInfo(source).Length;
                if (entries.Length >= MaximumEntries || size > Quota || entries.Sum(path => new FileInfo(path).Length) > Quota - size)
                    throw new IOException("Retained legacy spool quota reached; queued originals retained.");
                await using var snapshot = await LocalUploadSnapshot.CaptureAsync(source, expectedHash, ct);
                // Publish the manifest only after all sealed bytes reach disk.
                await using (var output = new FileStream(bytes, FileMode.CreateNew, FileAccess.Write, FileShare.None, 128 * 1024, FileOptions.Asynchronous))
                { await snapshot.Content.CopyToAsync(output, ct); output.Flush(true); }
                record = new(expectedOwner is null ? "neptune.legacy-original.v1" : "neptune.legacy-original.v2", scope, target.AbsoluteUri, snapshot.Sha256, snapshot.Content.Length, false, null, expectedOwner);
                await SaveAsync(manifest, record, ct);
            }
            if (record.Scope != scope || record.Target != target.AbsoluteUri) throw new InvalidDataException("Retained legacy origin binding changed.");
            if (record.Owner != expectedOwner)
                throw new LegacyOriginalOwnershipException("An original upload belongs to another folder mapping. Its bytes and operation are retained; review that original before reusing the Saturn folder.");
            input = new FileStream(bytes, FileMode.Open, FileAccess.Read, FileShare.Read, 128 * 1024, FileOptions.Asynchronous | FileOptions.SequentialScan);
            if (input.Length != record.Size || Convert.ToHexStringLower(await SHA256.HashDataAsync(input, ct)) != record.Hash)
                throw new InvalidDataException("Retained legacy source checksum changed; writes refused.");
            input.Position = 0;
            return new(record, manifest, bytes, input, owner);
        }
        catch { if (input is not null) await input.DisposeAsync(); await ReleaseAsync(owner); throw; }
    }
    internal async Task BindAsync(string? etag, CancellationToken ct)
    {
        if (_record.HasPrecondition) return;
        var next = _record with { HasPrecondition = true, Etag = etag };
        await SaveAsync(_manifest, next, ct); _record = next;
    }
    internal async Task ConfirmAsync()
    {
        await using var admission = await LockAsync(Path.Combine(Path.GetDirectoryName(_manifest)!, "owner.lock"), CancellationToken.None);
        await Content.DisposeAsync();
        File.Delete(_manifest); File.Delete(_bytes);
    }
    internal static IEnumerable<Uri> Pending(string directory, string scope, Uri root)
    {
        if (!Directory.Exists(directory)) yield break;
        Plain(directory);
        var paths = Directory.EnumerateFiles(directory, "*.json").Take(MaximumEntries + 1).ToArray();
        if (paths.Length > MaximumEntries) throw new InvalidDataException("Legacy spool inventory exceeds its bound.");
        foreach (var path in paths.Order(StringComparer.Ordinal))
        {
            var record = Read(path); var target = new Uri(record.Target);
            if (record.Scope == scope && root.IsBaseOf(target)) yield return target;
        }
    }
    internal static IReadOnlyList<Record> Inventory(string directory)
    {
        if (!Directory.Exists(directory)) return [];
        Plain(directory);
        var paths = Directory.EnumerateFiles(directory, "*.json").Take(MaximumEntries + 1).ToArray();
        if (paths.Length > MaximumEntries) throw new InvalidDataException("Legacy spool inventory exceeds its bound.");
        return paths.Select(Read).ToArray();
    }
    internal static bool HasAny(string directory)
        => Directory.Exists(directory) && (Inventory(directory).Count > 0 || Directory.EnumerateFiles(directory, "*.bin").Any());
    private static Record Read(string path)
    {
        Plain(path);
        if (new FileInfo(path).Length > 16 * 1024) throw new InvalidDataException("Legacy spool manifest limit exceeded.");
        var record = JsonSerializer.Deserialize<Record>(File.ReadAllBytes(path)) ?? throw new InvalidDataException("Invalid legacy spool manifest.");
        if (record.Schema is not ("neptune.legacy-original.v1" or "neptune.legacy-original.v2") || record.Size < 0 || record.Size > Quota
            || record.Schema == "neptune.legacy-original.v1" && record.Owner is not null
            || record.Schema == "neptune.legacy-original.v2" && (record.Owner is not { Length: 64 } || record.Owner.Any(c => !char.IsAsciiHexDigitLower(c)))
            || record.Hash.Length != 64 || record.Hash.Any(c => !char.IsAsciiHexDigitLower(c)))
            throw new InvalidDataException("Invalid legacy spool identity.");
        return record;
    }
    private static async Task SaveAsync(string path, Record record, CancellationToken ct)
    {
        var temporary = path + ".partial";
        Plain(temporary);
        var payload = JsonSerializer.SerializeToUtf8Bytes(record);
        if (payload.Length > 16 * 1024) throw new InvalidDataException("Legacy original manifest exceeds its bounded format; sealed bytes retained.");
        await using (var output = new FileStream(temporary, FileMode.Create, FileAccess.Write, FileShare.None))
        { await output.WriteAsync(payload, ct); output.Flush(true); }
        File.Move(temporary, path, overwrite: true);
    }
    private static void Plain(string path)
    {
        for (var part = Path.GetFullPath(path); !string.IsNullOrEmpty(part); part = Path.GetDirectoryName(part))
            if ((File.Exists(part) || Directory.Exists(part)) && (File.GetAttributes(part) & FileAttributes.ReparsePoint) != 0)
                throw new InvalidDataException("Legacy spool cannot traverse a reparse point.");
    }
    private static async Task<FileStream> LockAsync(string path, CancellationToken ct)
    {
        Plain(path);
        while (true)
        {
            ct.ThrowIfCancellationRequested();
            try { return new(path, FileMode.OpenOrCreate, FileAccess.ReadWrite, FileShare.None); }
            catch (IOException error) when (((uint)error.HResult & 0xffff) is 11 or 32 or 33)
            { await Task.Delay(25, ct); }
        }
    }
    private static async Task<FileStream> EntryLockAsync(string directory, string key, CancellationToken ct)
    {
        var path = Path.Combine(directory, key + ".lock"); Plain(path);
        while (true)
        {
            ct.ThrowIfCancellationRequested();
            await using (var admission = await LockAsync(Path.Combine(directory, "owner.lock"), ct))
            {
                try { return new(path, FileMode.OpenOrCreate, FileAccess.ReadWrite, FileShare.None); }
                catch (IOException error) when (((uint)error.HResult & 0xffff) is 11 or 32 or 33) { }
            }
            await Task.Delay(25, ct);
        }
    }
    private static async Task ReleaseAsync(FileStream owner)
    {
        var path = owner.Name;
        // All contenders acquire this short inventory lock before opening an
        // entry lock. Closing and unlinking under it is safe on Unix too: no
        // contender can hold an unlinked inode while another opens a new one.
        await using var admission = await LockAsync(Path.Combine(Path.GetDirectoryName(path)!, "owner.lock"), CancellationToken.None);
        owner.Dispose(); File.Delete(path);
    }
    public async ValueTask DisposeAsync() { await Content.DisposeAsync(); await ReleaseAsync(_owner); }
}
