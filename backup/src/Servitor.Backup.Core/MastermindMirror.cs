using System.Buffers.Binary;
using System.Globalization;
using System.Security.Cryptography;
using System.Text;

namespace Neptune.Core;

/// <summary>Decrypts the Tink AES-GCM-HKDF streaming framing used by Mastermind mirror exports.</summary>
public static class MastermindMirror
{
    public const string Protocol = "aes-gcm-hkdf-v1";
    public const string MediaType = "application/vnd.exocortex.mastermind-mirror";
    public const string ProtocolHeader = "X-Mastermind-Mirror-Encryption";
    public const string NonceHeader = "X-Mastermind-Mirror-Nonce";
    private const int SegmentSize = 1024 * 1024;
    private const int HeaderSize = 40;
    private const int TagSize = 16;

    internal static bool ValidChallenge(string? challenge) =>
        challenge is { Length: 32 } && challenge.All(c => c is >= '0' and <= '9' or >= 'a' and <= 'f');

    public static async Task DecryptAsync(string ciphertext, string destination, string credential,
        string challenge, long generation, CancellationToken cancellationToken)
    {
        if (Encoding.UTF8.GetByteCount(credential) < 32 || !ValidChallenge(challenge) || generation < 0)
            throw new InvalidDataException("The Mastermind mirror transfer key or context is invalid.");

        await using var source = new FileStream(ciphertext, FileMode.Open, FileAccess.Read, FileShare.Read,
            SegmentSize, FileOptions.Asynchronous | FileOptions.SequentialScan);
        var header = new byte[HeaderSize];
        await source.ReadExactlyAsync(header, cancellationToken);
        if (header[0] != HeaderSize || source.Length < HeaderSize + TagSize)
            throw new InvalidDataException("The Mastermind mirror encryption header is invalid.");

        var context = Encoding.ASCII.GetBytes("exocortex/mastermind/mirror/v1:" + challenge + ":" +
                                             generation.ToString(CultureInfo.InvariantCulture));
        var credentialBytes = Encoding.UTF8.GetBytes(credential);
        var key = SHA256.HashData(credentialBytes);
        CryptographicOperations.ZeroMemory(credentialBytes);
        var derived = HKDF.DeriveKey(HashAlgorithmName.SHA256, key, 32, header.AsSpan(1, 32).ToArray(), context);
        CryptographicOperations.ZeroMemory(key);
        using var cipher = new AesGcm(derived, TagSize);
        CryptographicOperations.ZeroMemory(derived);
        var nonce = new byte[12];
        header.AsSpan(33, 7).CopyTo(nonce);
        var encrypted = new byte[SegmentSize];
        var clear = new byte[SegmentSize - TagSize];
        await using var output = new FileStream(destination, FileMode.CreateNew, FileAccess.Write, FileShare.None,
            SegmentSize, FileOptions.Asynchronous | FileOptions.SequentialScan);
        if (!OperatingSystem.IsWindows())
            File.SetUnixFileMode(destination, UnixFileMode.UserRead | UnixFileMode.UserWrite);
        try
        {
            var remaining = source.Length - HeaderSize;
            for (uint index = 0; remaining > 0; index++)
            {
                var capacity = index == 0 ? SegmentSize - HeaderSize : SegmentSize;
                var count = (int)Math.Min(remaining, capacity);
                if (count < TagSize || (index != 0 && count == TagSize))
                    throw new InvalidDataException("The Mastermind mirror segment is incomplete.");
                await source.ReadExactlyAsync(encrypted.AsMemory(0, count), cancellationToken);
                remaining -= count;
                BinaryPrimitives.WriteUInt32BigEndian(nonce.AsSpan(7, 4), index);
                nonce[11] = remaining == 0 ? (byte)1 : (byte)0;
                cipher.Decrypt(nonce, encrypted.AsSpan(0, count - TagSize), encrypted.AsSpan(count - TagSize, TagSize),
                    clear.AsSpan(0, count - TagSize));
                await output.WriteAsync(clear.AsMemory(0, count - TagSize), cancellationToken);
            }
            await output.FlushAsync(cancellationToken);
        }
        catch (CryptographicException error)
        {
            throw new InvalidDataException("The Mastermind mirror failed authentication.", error);
        }
        finally
        {
            CryptographicOperations.ZeroMemory(clear);
        }
    }
}
