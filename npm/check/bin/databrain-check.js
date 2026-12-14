#!/usr/bin/env node
// Runs the databrain-check binary for this computer. The binary comes from one
// of the @databrainhq/check-<os>-<cpu> packages, which npm installs as an
// optional dependency for the matching platform only. Nothing is downloaded at
// install time and no install script runs.
"use strict";
const { spawnSync } = require("child_process");

const key = `${process.platform}-${process.arch}`;
const supported = ["linux-x64", "linux-arm64", "darwin-x64", "darwin-arm64", "win32-x64", "win32-arm64"];
const exe = process.platform === "win32" ? "databrain-check.exe" : "databrain-check";

let bin;
try {
  bin = require.resolve(`@databrainhq/check-${key}/bin/${exe}`);
} catch {
  console.error(
    `databrain-check: no build for ${key}.\n` +
      `Supported: ${supported.join(", ")}.\n` +
      (supported.includes(key)
        ? "The platform package did not install. Install again without --no-optional / --omit=optional.\n"
        : "") +
      "Or download a build: https://github.com/koushik-databrain/databrain-check/releases"
  );
  process.exit(1);
}

const r = spawnSync(bin, process.argv.slice(2), { stdio: "inherit" });
if (r.error) {
  console.error(`databrain-check: ${r.error.message}`);
  process.exit(1);
}
if (r.signal) process.kill(process.pid, r.signal);
process.exit(r.status ?? 1);
