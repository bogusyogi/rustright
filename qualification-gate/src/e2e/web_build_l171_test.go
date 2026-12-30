package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// L171's frozen historical witness uses stand-ins. This companion builds
// actual HTML using a dependency-free pnpm script, then observes Gate's verdict.
func TestL171RealWebBuildAndFailurePropagation(t *testing.T) {
	for _, native := range []string{"node", "pnpm"} {
		if _, err := exec.LookPath(native); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("required hosted web tool %s is unavailable: %v", native, err)
			}
			t.Skipf("%s not installed: %v", native, err)
		}
	}
	j := newJourney(t)
	const page = "<!doctype html><title>{{TITLE}}</title>\n"
	j.write(".gitignore", "node_modules/\n")
	j.write("package.json", `{"name":"gate-web-witness","version":"1.0.0","private":true,"scripts":{"build":"node build.mjs"}}`)
	j.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
	j.write("page.html", page)
	j.write("title.txt", "Gate web witness\n")
	j.write("build.mjs", `import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
const html = readFileSync("page.html", "utf8");
const title = readFileSync("title.txt", "utf8").trim();
if (!html.includes("{{TITLE}}")) throw new Error("template token is missing");
writeFileSync(join(process.env.GATE_TARGET_DIR, "index.html"), html.replace("{{TITLE}}", title));
`)
	j.plan(planOf(nil, map[string]any{
		"id": "web", "dir": ".", "kind": "node",
		"reads": []string{"package.json", "pnpm-lock.yaml", "build.mjs", "page.html", "title.txt"},
		"build": []any{makes("pnpm run build", "index.html")},
	}))
	j.ask(0, "build", "--workspace", "web")
	code, stored := gateJSON(t, j.envBox, "stored", "--workspace", "web", "--to", "build")
	folder, _ := at(stored, "workspaces", "web", "stored", 0, "folder").(string)
	if code != 0 || folder == "" {
		t.Fatalf("real web build output not stored: %d %v", code, stored)
	}
	if got := readText(t, filepath.Join(folder, "index.html")); got != "<!doctype html><title>Gate web witness</title>\n" {
		t.Fatalf("wrong built HTML: %q", got)
	}
	j.write("page.html", "<!doctype html><title>Broken template</title>\n")
	contains(t, "real web build failure", j.say(1, "build", "--workspace", "web"), "workspace web: fail", "build:1")
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "web", "--to", "build"); code == 0 || doc["build_status"] == "pass" {
		t.Fatalf("previous HTML admitted for failed template: %d %v", code, doc)
	}
}
