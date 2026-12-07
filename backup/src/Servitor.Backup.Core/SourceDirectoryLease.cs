namespace Neptune.Core;

// Reuse the native ancestry guard for cooperative legacy capture too. Parent
// handles live only while bytes are read, never across network transfers.
public static class SourceDirectoryLease
{
    public static IDisposable HoldForFile(string file)
    {
        var parent = Path.GetDirectoryName(Path.GetFullPath(file))!;
        if (OperatingSystem.IsWindows()) return WindowsBootstrapSourceCapture.HoldDirectoryPath(parent);
        for (var path = parent; !string.IsNullOrEmpty(path); path = Path.GetDirectoryName(path))
            if (File.GetAttributes(path).HasFlag(FileAttributes.ReparsePoint)) throw new IOException("Source ancestry contains a reparse point.");
        return new Empty();
    }
    public static void RequireFilePath(FileStream stream, string file)
    {
        if (OperatingSystem.IsWindows()) WindowsBootstrapSourceCapture.RequireHandlePath(stream.SafeFileHandle, Path.GetFullPath(file));
        else if (File.GetAttributes(file).HasFlag(FileAttributes.ReparsePoint)) throw new IOException("Source is a reparse point.");
    }
    private sealed class Empty : IDisposable { public void Dispose() { } }
}
