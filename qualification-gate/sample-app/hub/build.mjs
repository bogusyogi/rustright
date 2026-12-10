// The hub's frontend build, as an app's `npm run build` is: index.html and
// src/ into dist/, which tauri.conf.json names and the gate's setup step
// declares as its output, with a manifest of what it wrote.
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
writeFileSync(join(here, "dist", "manifest.json"), JSON.stringify(manifest) + "\n");
