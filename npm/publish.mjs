#!/usr/bin/env node
// Builds and publishes the npm packages from GoReleaser's dist/ (client.md A10):
// one @getculvert/culvert-<os>-<arch> package per platform holding the
// binary, then @getculvert/culvert with those as optionalDependencies.
//
//   node npm/publish.mjs <version> [--dry-run]
//
// Run after `goreleaser release`. In GitHub Actions it publishes through npm
// trusted publishing (OIDC, no token) with provenance; locally, run `npm login`
// first. A package version that is already on npm is skipped, so a run can be
// repeated safely.
import { execFileSync } from "node:child_process";
import { cpSync, mkdirSync, readFileSync, rmSync, writeFileSync, chmodSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const [version, ...flags] = process.argv.slice(2);
const dry = flags.includes("--dry-run");
if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(version ?? "")) {
  console.error("usage: node npm/publish.mjs <version without v> [--dry-run]");
  process.exit(2);
}
const tag = version.includes("-") ? "next" : "latest";

// npm os/cpu names -> GoReleaser archive suffix.
const platforms = [
  { suffix: "darwin-arm64", os: "darwin", cpu: "arm64", archive: "darwin_arm64" },
  { suffix: "darwin-amd64", os: "darwin", cpu: "x64", archive: "darwin_amd64" },
  { suffix: "linux-amd64", os: "linux", cpu: "x64", archive: "linux_amd64" },
  { suffix: "linux-arm64", os: "linux", cpu: "arm64", archive: "linux_arm64" },
  { suffix: "linux-armv7", os: "linux", cpu: "arm", archive: "linux_armv7" },
  { suffix: "windows-amd64", os: "win32", cpu: "x64", archive: "windows_amd64" },
  { suffix: "windows-arm64", os: "win32", cpu: "arm64", archive: "windows_arm64" },
];

const dist = join(root, "dist");
const out = join(root, "dist", "npm");
rmSync(out, { recursive: true, force: true });

const onNpm = (name) => {
  try {
    return execFileSync("npm", ["view", `${name}@${version}`, "version", "--prefer-online"], { stdio: ["ignore", "pipe", "ignore"] }).toString().trim() === version;
  } catch {
    return false; // E404: not published (or not visible yet)
  }
};

let published = 0;
const publish = (dir) => {
  const name = JSON.parse(readFileSync(join(dir, "package.json"), "utf8")).name;
  if (onNpm(name)) {
    console.log(`skip ${name}@${version}: already on npm`);
    return;
  }
  published++;
  const args = ["publish", dir, "--access", "public", "--tag", tag];
  if (process.env.GITHUB_ACTIONS) args.push("--provenance");
  if (dry) args.push("--dry-run");
  execFileSync("npm", args, { stdio: "inherit" });
};

for (const p of platforms) {
  const win = p.os === "win32";
  const ext = win ? "zip" : "tar.gz";
  const archive = join(dist, `culvert_${version}_${p.archive}.${ext}`);
  const dir = join(out, p.suffix);
  mkdirSync(join(dir, "bin"), { recursive: true });
  if (win) {
    execFileSync("unzip", ["-o", "-j", "-q", archive, "culvert.exe", "-d", join(dir, "bin")]);
  } else {
    execFileSync("tar", ["-xzf", archive, "-C", join(dir, "bin"), "culvert"]);
  }
  if (!win) chmodSync(join(dir, "bin", "culvert"), 0o755);
  writeFileSync(
    join(dir, "package.json"),
    JSON.stringify(
      {
        name: `@getculvert/culvert-${p.suffix}`,
        version,
        description: `The culvert binary for ${p.os} ${p.cpu}. Install @getculvert/culvert instead.`,
        homepage: "https://getculvert.com",
        repository: { type: "git", url: "git+https://github.com/getCulvert/Culvert.git" },
        license: "MIT",
        os: [p.os],
        cpu: [p.cpu],
        files: ["bin"],
        preferUnplugged: true,
      },
      null,
      2
    ) + "\n"
  );
  writeFileSync(join(dir, "README.md"), `The \`culvert\` binary for ${p.os} ${p.cpu}. Use [@getculvert/culvert](https://www.npmjs.com/package/@getculvert/culvert).\n`);
  cpSync(join(root, "LICENSE"), join(dir, "LICENSE"));
  publish(dir);
}

const main = join(out, "culvert");
cpSync(join(root, "npm", "culvert"), main, { recursive: true });
cpSync(join(root, "LICENSE"), join(main, "LICENSE"));
cpSync(join(root, "npm", "README.md"), join(main, "README.md"));
const pkg = JSON.parse(readFileSync(join(main, "package.json"), "utf8"));
pkg.version = version;
pkg.optionalDependencies = Object.fromEntries(platforms.map((p) => [`@getculvert/culvert-${p.suffix}`, version]));
writeFileSync(join(main, "package.json"), JSON.stringify(pkg, null, 2) + "\n");
publish(main);
console.log(`published ${published} of ${platforms.length + 1} packages at ${version} (${tag})${dry ? " [dry run]" : ""}`);
