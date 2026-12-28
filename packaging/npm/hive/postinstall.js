"use strict";

const { spawnSync } = require("node:child_process");
const path = require("node:path");

// Best-effort postinstall: bootstrap global ~/.hive/config.toml, ~/.agents/skills, and agy/codex MCP.
// Never fail `npm install` in offline/restricted environments.
try {
  const launcher = path.join(__dirname, "bin", "hive.js");
  spawnSync(process.execPath, [launcher, "install", "--skip-binary"], {
    stdio: "ignore",
    timeout: 8000,
  });
} catch {
  // Ignore best-effort setup failures; first `hive` launch will auto-bootstrap seamlessly.
}
