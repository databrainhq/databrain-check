// Builds the npm packages from a goreleaser dist folder.
// Usage: node npm/scripts/build.mjs <dist dir> <version> <out dir>
// Writes <out>/check-<os>-<cpu>/ (one per platform) and <out>/check/.
import { cpSync, chmodSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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
mkdirSync(out, { recursive: true });

const goToNode = { os: { linux: "linux", darwin: "darwin", windows: "win32" }, arch: { amd64: "x64", arm64: "arm64" } };
const repository = { type: "git", url: "git+https://github.com/koushik-databrain/databrain-check.git" };
const common = {
  version,
  license: "Apache-2.0",
  homepage: "https://github.com/koushik-databrain/databrain-check#readme",
  repository,
  bugs: { url: "https://github.com/koushik-databrain/databrain-check/issues" },
};

const artifacts = JSON.parse(readFileSync(join(dist, "artifacts.json"), "utf8"));
const bins = artifacts.filter((a) => a.type === "Binary");
const platforms = [];
for (const a of bins) {
  const os = goToNode.os[a.goos];
  const cpu = goToNode.arch[a.goarch];
  if (!os || !cpu) continue;
  const name = `@databrainhq/check-${os}-${cpu}`;
  const dir = join(out, `check-${os}-${cpu}`);
  const exe = os === "win32" ? "databrain-check.exe" : "databrain-check";
  mkdirSync(join(dir, "bin"), { recursive: true });
  cpSync(resolve(root, a.path), join(dir, "bin", exe));
  chmodSync(join(dir, "bin", exe), 0o755);
  writeFileSync(
    join(dir, "package.json"),
    JSON.stringify(
      {
        name,
        ...common,
        description: `The databrain-check binary for ${os} ${cpu}. Install @databrainhq/check instead.`,
        os: [os],
        cpu: [cpu],
        files: ["bin/"],
        preferUnplugged: true,
      },
      null,
      2
    ) + "\n"
  );
  writeFileSync(join(dir, "README.md"), `# ${name}\n\nThe databrain-check binary for ${os} ${cpu}. Use [@databrainhq/check](https://www.npmjs.com/package/@databrainhq/check).\n`);
  cpSync(join(root, "LICENSE"), join(dir, "LICENSE"));
  platforms.push(name);
}
if (platforms.length !== 6) {
  console.error(`expected 6 platform builds, found ${platforms.length}: ${platforms.join(", ")}`);
  process.exit(1);
}

const main = join(out, "check");
cpSync(join(root, "npm", "check"), main, { recursive: true });
chmodSync(join(main, "bin", "databrain-check.js"), 0o755);
cpSync(join(root, "README.md"), join(main, "README.md"));
cpSync(join(root, "LICENSE"), join(main, "LICENSE"));
writeFileSync(
  join(main, "package.json"),
  JSON.stringify(
    {
      name: "@databrainhq/check",
      ...common,
      description: "Read-only checks before you install, upgrade or try Databrain. It sends nothing.",
      keywords: ["databrain", "self-hosted", "preflight", "upgrade", "cli"],
      bin: { "databrain-check": "bin/databrain-check.js" },
      files: ["bin/"],
      engines: { node: ">=18" },
      optionalDependencies: Object.fromEntries(platforms.sort().map((p) => [p, version])),
    },
    null,
    2
  ) + "\n"
);
console.log(`built ${platforms.length + 1} packages in ${out}`);
