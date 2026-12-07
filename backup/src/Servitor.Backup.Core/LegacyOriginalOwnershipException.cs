namespace Neptune.Core;

public sealed class LegacyOriginalOwnershipException(string message) : InvalidOperationException(message);
