// Prints one version pin from right-release.config.mjs, read in the repository root (the working directory).
// Usage: node .github/scripts/rightkit-release-version.mjs version|rightkitRelease
// Ends red (exit 1) when the pin is missing or is not x.y.z, so an empty value can never reach `npm install @rightkit/release@`
// (26 December 2026: the Windows job read the pin through a quoted `node -e` that PowerShell may pass on wrongly).
import path from "node:path";
import { pathToFileURL } from "node:url";

const FIELDS = new Set(["version", "rightkitRelease"]);
const SEMVER = /^\d+\.\d+\.\d+$/;
const field = process.argv[2];

if (process.argv.length !== 3 || !FIELDS.has(field)) {
  console.error("usage: node .github/scripts/rightkit-release-version.mjs version|rightkitRelease");
  process.exit(2);
}
const config = (await import(pathToFileURL(path.resolve("right-release.config.mjs")).href)).default;
const value = config?.[field];
if (typeof value !== "string" || !SEMVER.test(value)) {
  console.error(`rightkit-release-version: ${field} in right-release.config.mjs is not x.y.z: ${JSON.stringify(value ?? null)}`);
  process.exit(1);
}
console.log(value);
