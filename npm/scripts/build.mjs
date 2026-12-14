// Builds the npm package from a goreleaser dist folder.
// Usage: node npm/scripts/build.mjs <dist dir> <version> <out dir>
// The package holds a small launcher and the SHA-256 of each raw binary in
// the GitHub release; the launcher downloads and checks the one it needs.
import { chmodSync, cpSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

const [dist, version, outArg] = process.argv.slice(2);
if (!dist || !version || !outArg) {
  console.error("usage: build.mjs <dist dir> <version> <out dir>");
  process.exit(64);
}
if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(version)) {
  console.error(`bad version ${version}`);
  process.exit(64);
}
const root = resolve(import.meta.dirname, "..", "..");
const out = resolve(outArg);
rmSync(out, { recursive: true, force: true });

// Raw binaries are listed in checksums.txt as databrain-check_<version>_<os>_<arch>[.exe].
const want = ["linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64", "windows_amd64", "windows_arm64"];
const sums = {};
for (const line of readFileSync(join(dist, "checksums.txt"), "utf8").split("\n")) {
  const [sha, file] = line.trim().split(/\s+/);
  const m = file && file.match(/^databrain-check_(.+)_([a-z]+_[a-z0-9]+)(\.exe)?$/);
  if (m && m[1] === version && want.includes(m[2])) sums[m[2]] = { file, sha256: sha };
}
const missing = want.filter((k) => !sums[k]);
if (missing.length) {
  console.error(`checksums.txt has no raw binary for: ${missing.join(", ")}`);
  process.exit(1);
}

cpSync(join(root, "npm", "check"), out, { recursive: true });
chmodSync(join(out, "bin", "databrain-check.js"), 0o755);
cpSync(join(root, "README.md"), join(out, "README.md"));
cpSync(join(root, "LICENSE"), join(out, "LICENSE"));
writeFileSync(join(out, "checksums.json"), JSON.stringify(sums, null, 2) + "\n");
writeFileSync(
  join(out, "package.json"),
  JSON.stringify(
    {
      name: "@databrainhq/check",
      version,
      description: "Read-only checks before you install, upgrade or try Databrain. It sends nothing.",
      keywords: ["databrain", "self-hosted", "preflight", "upgrade", "cli"],
      license: "Apache-2.0",
      homepage: "https://github.com/databrainhq/databrain-check#readme",
      repository: { type: "git", url: "git+https://github.com/databrainhq/databrain-check.git" },
      bugs: { url: "https://github.com/databrainhq/databrain-check/issues" },
      bin: { "databrain-check": "bin/databrain-check.js" },
      files: ["bin/", "checksums.json"],
      engines: { node: ">=18" },
    },
    null,
    2
  ) + "\n"
);
console.log(`built @databrainhq/check ${version} in ${out}`);
