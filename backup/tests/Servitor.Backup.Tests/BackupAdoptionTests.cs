using System.Net;
using System.Net.Http.Json;
using System.Security.Cryptography;
using System.Text;
using Neptune.Core;
using Xunit;

namespace Servitor.Backup.Tests;

public sealed class BackupAdoptionTests
{
    [Fact]
    public async Task ExistingRunUsesItsOriginalIdentityAndResumesAtTheServerOffset()
    {
        var token = TestContext.Current.CancellationToken;
        var root = Directory.CreateTempSubdirectory("servitor-adoption-");
        try
        {
            const string legacyClientId = "client-00000000000000000000000000000001";
            const string legacyRunId = "legacyRun";
            var data = "existing exact backup bytes"u8.ToArray();
            var checksum = Convert.ToHexStringLower(SHA256.HashData(data));
            var now = DateTimeOffset.UtcNow;
            var journalPath = Path.Combine(root.FullName, "neptune.db");
            var spoolPath = Path.Combine(root.FullName, "existing-spool.zip");
            await File.WriteAllTextAsync(Path.Combine(root.FullName, "client-instance-id"), legacyClientId, token);
            await File.WriteAllBytesAsync(spoolPath, data, token);
            var legacyStore = new NeptuneStateStore(journalPath);
            await legacyStore.InitializeAsync(token);
            await legacyStore.AddRunAsync(new BackupRun(legacyRunId, "mastermind", legacyClientId, "retry-wait",
                spoolPath, data.Length, checksum, "existing-saturn-run", 0, 1, now, now, null, 73), token);

            var adoptedClientId = await new ClientIdentityStore(root.FullName).GetOrCreateAsync(token);
            var adoptedStore = new NeptuneStateStore(journalPath);
            await adoptedStore.InitializeAsync(token);
            var run = Assert.Single(await adoptedStore.ListRecoverableRunsAsync(adoptedClientId, token));
            Assert.Equal(legacyClientId, adoptedClientId);
            Assert.Equal(legacyRunId, run.RunId);
            Assert.Equal(73, run.ExportGeneration);
            Assert.Equal(spoolPath, run.SpoolPath);
            Assert.Equal(checksum, run.Sha256);
            var key = new BackupCoordinator(adoptedStore, adoptedClientId, root.FullName).CreateIdempotencyKey(run);
            var expectedKey = "neptune-" + Convert.ToHexStringLower(SHA256.HashData(
                Encoding.UTF8.GetBytes($"{legacyClientId}\nmastermind\n{legacyRunId}")));
            var transport = new ExistingSaturnRun(data, checksum, expectedKey);
            using var http = new HttpClient(transport);

            var receipt = await new SaturnBackupClient(http).UploadAsync(new Uri("https://saturn.test/api/v1/backups/"),
                "existing-deployment", "existing-producer-token", run, key, "0.2.2", token);

            Assert.Equal("existing-saturn-run", receipt.RunId);
            Assert.Equal(checksum, receipt.Sha256);
            Assert.Equal(data.Length, receipt.SizeBytes);
            Assert.Equal(1, transport.Completed);
        }
        finally
        {
            root.Delete(true);
        }
    }

    private sealed class ExistingSaturnRun(byte[] archive, string checksum, string expectedKey) : HttpMessageHandler
    {
        private const string Base = "/api/v1/backups/";
        private const string Run = Base + "existing-deployment/runs/existing-saturn-run";
        private int offset = 7;
        public int Completed { get; private set; }

        protected override async Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken token)
        {
            var path = request.RequestUri!.AbsolutePath;
            if (request.Method == HttpMethod.Get && path == Base + "capabilities")
                return Json(new { schema = "saturn.backup-ingest.capabilities.v1", protocolVersion = 1,
                    resumable = true, checksum = "sha256", maxChunkBytes = 64, archiveEncryptionDeclaredPerRun = true });
            Assert.Equal("existing-producer-token", request.Headers.Authorization?.Parameter);
            if (request.Method == HttpMethod.Post && path == Base + "existing-deployment/runs")
            {
                Assert.Equal(expectedKey, Assert.Single(request.Headers.GetValues("Idempotency-Key")));
                var body = await request.Content!.ReadFromJsonAsync<System.Text.Json.JsonElement>(token);
                Assert.True(body.GetProperty("encrypted").GetBoolean());
                return Json(new { id = "existing-saturn-run", state = "uploading", receivedSize = offset });
            }
            if (request.Method == HttpMethod.Head && path == Run + "/upload") return OffsetResponse();
            if (request.Method == HttpMethod.Patch && path == Run + "/upload")
            {
                Assert.Equal(offset.ToString(), Assert.Single(request.Headers.GetValues("Upload-Offset")));
                var bytes = await request.Content!.ReadAsByteArrayAsync(token);
                Assert.Equal(archive[offset..], bytes);
                offset += bytes.Length;
                return OffsetResponse();
            }
            Assert.Equal(HttpMethod.Post, request.Method);
            Assert.Equal(Run + "/complete", path);
            Assert.Equal(archive.Length, offset);
            Completed++;
            return Json(new { receipt = new BackupReceipt("receipt", "existing-saturn-run", "existing-service", "existing-deployment",
                "backups/mastermind/existing-deployment/archive.zip", archive.Length, checksum, DateTimeOffset.UtcNow) });
        }

        private HttpResponseMessage OffsetResponse()
        {
            var response = new HttpResponseMessage(HttpStatusCode.NoContent);
            response.Headers.Add("Upload-Offset", offset.ToString());
            return response;
        }

        private static HttpResponseMessage Json(object body) => new(HttpStatusCode.OK) { Content = JsonContent.Create(body) };
    }
}
