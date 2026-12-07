import { createPublicKey } from "node:crypto";
import fs from "node:fs";

const [templatePath, publicKeyPath, outputPath, version, tag = `updater-v${version}`] = process.argv.slice(2);
const repository = process.env.GITHUB_REPOSITORY || "psewdon1m-exocortex/servitor";
if (!templatePath || !publicKeyPath || !outputPath || !/^\d+\.\d+\.\d+$/.test(version ?? "")) {
  throw new Error("Usage: build-bootstrap.mjs <template> <public-key.pem> <output> <version> [tag]");
}
if (tag !== `servitor-v${version}` && tag !== `updater-v${version}`) {
  throw new Error("Release tag must identify the exact Servitor version");
}
if (!/^[a-zA-Z0-9][a-zA-Z0-9_.-]*\/[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(repository)) {
  throw new Error("Release repository must be a GitHub owner and repository name");
}
const publicPem = fs.readFileSync(publicKeyPath, "utf8");
const publicKey = createPublicKey(publicPem);
if (publicKey.asymmetricKeyType !== "rsa" || (publicKey.asymmetricKeyDetails?.modulusLength ?? 0) < 3072) {
  throw new Error("Updater bootstrap requires an RSA public key with at least 3072 bits");
}
if (/PRIVATE KEY/.test(publicPem)) throw new Error("Refusing to embed private key material");
const template = fs.readFileSync(templatePath, "utf8");
for (const placeholder of ["__UPDATER_BOOTSTRAP_RELEASE_VERSION__", "__UPDATER_BOOTSTRAP_PUBLIC_KEY_BASE64__", "__UPDATER_BOOTSTRAP_REPOSITORY__", "__UPDATER_BOOTSTRAP_TAG__"]) {
  if (template.split(placeholder).length !== 2) throw new Error(`Expected exactly one ${placeholder} placeholder`);
}
const output = template
  .replace("__UPDATER_BOOTSTRAP_REPOSITORY__", repository)
  .replace("__UPDATER_BOOTSTRAP_RELEASE_VERSION__", version)
  .replace("__UPDATER_BOOTSTRAP_TAG__", tag)
  .replace("__UPDATER_BOOTSTRAP_PUBLIC_KEY_BASE64__", Buffer.from(publicPem).toString("base64"));
if (output.includes("__UPDATER_BOOTSTRAP_") || /PRIVATE KEY/.test(output)) throw new Error("Unsafe generated bootstrap");
fs.writeFileSync(outputPath, output, { mode: 0o755 });
