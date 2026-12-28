#!/usr/bin/env node
"use strict";

const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");

const PLATFORM_MAP = {
  "darwin-arm64": "@wanyakun/hive-darwin-arm64",
  "darwin-x64": "@wanyakun/hive-darwin-x64",
  "linux-arm64": "@wanyakun/hive-linux-arm64",
  "linux-x64": "@wanyakun/hive-linux-x64",
};

function resolveBinaryPath() {
  if (process.env.HIVE_NPM_BINARY_PATH && fs.existsSync(process.env.HIVE_NPM_BINARY_PATH)) {
    return process.env.HIVE_NPM_BINARY_PATH;
  }
  const key = `${process.platform}-${process.arch}`;
  const pkgName = PLATFORM_MAP[key];
  if (!pkgName) {
    console.error(`Error: @wanyakun/hive does not support platform ${key}`);
    process.exit(1);
  }
  try {
    const pkgJsonPath = require.resolve(`${pkgName}/package.json`);
    const binPath = path.join(path.dirname(pkgJsonPath), "bin", "hive");
    if (fs.existsSync(binPath)) {
      return binPath;
    }
  } catch {
    // Fallback to sibling staging directory if running locally before npm publish.
    const localCandidate = path.resolve(__dirname, "..", "..", "platforms", key, "bin", "hive");
    if (fs.existsSync(localCandidate)) {
      return localCandidate;
    }
  }
  console.error(`Error: native binary package ${pkgName} not found. Reinstall via npm i -g @wanyakun/hive or run make install.`);
  process.exit(1);
}

const bin = resolveBinaryPath();
const result = spawnSync(bin, process.argv.slice(2), {
  stdio: "inherit",
});

if (result.error) {
  console.error(`Failed to launch hive: ${result.error.message}`);
  process.exit(1);
}
if (result.signal) {
  process.kill(process.pid, result.signal);
}
process.exit(result.status ?? 0);
