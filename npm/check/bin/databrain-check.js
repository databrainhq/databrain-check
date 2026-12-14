#!/usr/bin/env node
// Runs databrain-check. On first use it downloads the one binary for this
// computer from this version's GitHub release, checks its SHA-256 against the
// hash shipped inside this npm package, and keeps it in a cache folder.
// Nothing runs at install time.
//
// Offline or behind a proxy: download the binary yourself and set
// DATABRAIN_CHECK_BINARY=/path/to/it. It is checked against the same hash.
"use strict";
const { spawnSync } = require("child_process");
const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");

const pkg = require("../package.json");
const sums = require("../checksums.json");
const REPO = "databrainhq/databrain-check";

const goos = { linux: "linux", darwin: "darwin", win32: "windows" }[process.platform];
const goarch = { x64: "amd64", arm64: "arm64" }[process.arch];
const entry = goos && goarch && sums[`${goos}_${goarch}`];
if (!entry) {
  fail(`no build for ${process.platform} ${process.arch}. Supported: ${Object.keys(sums).join(", ")}.`);
}

function fail(msg) {
  console.error(`databrain-check: ${msg}`);
  process.exit(1);
}

function sha256(file) {
  return crypto.createHash("sha256").update(fs.readFileSync(file)).digest("hex");
}

function cacheDir() {
  if (process.env.DATABRAIN_CHECK_CACHE) return process.env.DATABRAIN_CHECK_CACHE;
  if (process.platform === "win32" && process.env.LOCALAPPDATA) return path.join(process.env.LOCALAPPDATA, "databrain-check");
  return path.join(process.env.XDG_CACHE_HOME || path.join(os.homedir(), ".cache"), "databrain-check");
}

async function binary() {
  const given = process.env.DATABRAIN_CHECK_BINARY;
  if (given) {
    if (sha256(given) !== entry.sha256) fail(`${given} does not match the SHA-256 for ${pkg.version} ${goos} ${goarch}.`);
    return given;
  }
  const dir = path.join(cacheDir(), pkg.version);
  const file = path.join(dir, entry.file);
  if (fs.existsSync(file) && sha256(file) === entry.sha256) {
    if (process.platform !== "win32") fs.chmodSync(file, 0o755);
    return file;
  }

  const url = `https://github.com/${REPO}/releases/download/v${pkg.version}/${entry.file}`;
  console.error(`databrain-check: first run, downloading ${entry.file} from GitHub...`);
  let res;
  try {
    res = await fetch(url, { redirect: "follow" });
  } catch (e) {
    fail(`download failed (${e.cause?.code || e.message}). Download ${url} yourself and set DATABRAIN_CHECK_BINARY to its path.`);
  }
  if (!res.ok) fail(`download failed: HTTP ${res.status} for ${url}`);
  const body = Buffer.from(await res.arrayBuffer());
  const got = crypto.createHash("sha256").update(body).digest("hex");
  if (got !== entry.sha256) fail("the download does not match the SHA-256 in this package. Nothing was run.");
  fs.mkdirSync(dir, { recursive: true });
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, body, { mode: 0o755 });
  fs.renameSync(tmp, file);
  console.error("databrain-check: checksum ok");
  return file;
}

binary().then((bin) => {
  const r = spawnSync(bin, process.argv.slice(2), { stdio: "inherit" });
  if (r.error) fail(r.error.message);
  if (r.signal) process.kill(process.pid, r.signal);
  process.exit(r.status ?? 1);
});
