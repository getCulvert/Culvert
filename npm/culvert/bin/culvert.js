#!/usr/bin/env node
// Launcher for @getculvert/culvert (client.md A10). npm installs only the
// optional dependency that matches this machine, @getculvert/culvert-<os>-<arch>,
// which holds the native binary. This file finds it and runs it with the same
// arguments, stdio and exit code. No network access, no install scripts.
"use strict";

const { spawn } = require("node:child_process");
const path = require("node:path");

const platforms = {
  "darwin arm64": "darwin-arm64",
  "darwin x64": "darwin-amd64",
  "linux x64": "linux-amd64",
  "linux arm64": "linux-arm64",
  "linux arm": "linux-armv7",
  "win32 x64": "windows-amd64",
  "win32 arm64": "windows-arm64",
};

const key = `${process.platform} ${process.arch}`;
const suffix = platforms[key];
if (!suffix) {
  console.error(`culvert: no build for ${key}. See https://getculvert.com/docs/installation`);
  process.exit(1);
}
const pkg = `@getculvert/culvert-${suffix}`;
const exe = process.platform === "win32" ? "culvert.exe" : "culvert";

let bin;
try {
  bin = path.join(path.dirname(require.resolve(`${pkg}/package.json`)), "bin", exe);
} catch {
  console.error(
    `culvert: the package ${pkg} is missing. It's an optional dependency, so it was\n` +
      `probably skipped (for example by --no-optional or --omit=optional). Reinstall with:\n` +
      `  npm i -g @getculvert/culvert`
  );
  process.exit(1);
}

const child = spawn(bin, process.argv.slice(2), { stdio: "inherit" });
// Ctrl-C reaches the whole process group, so culvert gets it directly and
// shuts down cleanly; the launcher just waits. Signals sent only to this
// process (a CI runner or container stopping) are passed on.
process.on("SIGINT", () => {});
for (const sig of ["SIGTERM", "SIGHUP"]) {
  process.on(sig, () => child.kill(sig));
}
child.on("error", (err) => {
  console.error(`culvert: couldn't start ${bin}: ${err.message}`);
  process.exit(1);
});
child.on("exit", (code, signal) => {
  if (signal) {
    process.removeAllListeners(signal);
    process.kill(process.pid, signal);
  } else {
    process.exit(code ?? 1);
  }
});
