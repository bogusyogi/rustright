// The hub's frontend build, as an app's `npm run build` is: index.html and
// src/ into dist/, which tauri.conf.json names, and a manifest of what it
// wrote into the gate's target folder, the setup step's declared output.
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const files = { "index.html": join(here, "index.html"), "main.js": join(here, "src", "main.js") };
const manifest = {};
mkdirSync(join(here, "dist"), { recursive: true });
for (const [name, from] of Object.entries(files)) {
  const bytes = readFileSync(from);
  writeFileSync(join(here, "dist", name), bytes);
  manifest[name] = createHash("sha256").update(bytes).digest("hex");
}
const target = process.env.CARGO_TARGET_DIR;
if (!target) throw new Error("no CARGO_TARGET_DIR: the gate's setup step runs this");
mkdirSync(join(target, "frontend"), { recursive: true });
writeFileSync(join(target, "frontend", "manifest.json"), JSON.stringify(manifest) + "\n");
