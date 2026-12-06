namespace Neptune.Core;

public sealed class MirrorVerificationChangedException() : IOException("Source changes arrived during remote verification; the old cleanup plan was not applied.");
