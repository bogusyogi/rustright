package main

import (
	"strings"
	"testing"
)

func producerFixture(t *testing.T, origin string) func(pin) string {
	t.Helper()
	repo := newRepo(t)
	repo.git("remote", "add", "origin", origin)
	docs := map[string]string{
		"packages/logs/package.json":              "{\"name\":\"@rightkit/logs\",\"version\":\"0.1.11\"}",
		"packages/react-shell/package.json":       "{\"name\":\"@rightkit/react-shell\",\"version\":\"0.9.5\"}",
		"crates/rightkit-daemon/Cargo.toml":       "[package]\nname = \"rightkit-daemon\"\nversion = \"0.9.13\"\n",
		"package.json":                            `{"name":"rightkit-shared","private":true,"devDependencies":{"@rightkit/ci":"workspace:*"}}`,
		"Cargo.toml":                              "[workspace]\nmembers = [\"crates/*\"]\n",
		"pnpm-workspace.yaml":                     "packages:\n  - packages/*\n",
		"crates/a/Cargo.toml":                     "[package]\nname = \"rightkit-a\"\nversion = \"1.0.0\"\n[dependencies]\nrightkit-b = { path = \"../b\", version = \"1.0.0\" }\n",
		"crates/b/Cargo.toml":                     "[package]\nname = \"rightkit-b\"\nversion = \"1.0.0\"\n",
		"crates/escape/Cargo.toml":                "[package]\nname = \"rightkit-escape\"\n[dependencies]\nrightkit-b = { path = \"../../../outside\" }\n",
		"packages/ci/package.json":                `{"name":"@rightkit/ci","version":"1.0.0"}`,
		"packages/app/package.json":               `{"name":"@rightkit/app","dependencies":{"@rightkit/ci":"workspace:^","@rightkit/logs":"^0.1.6"},"peerDependencies":{"@rightkit/ci":"workspace:*","@rightkit/react-shell":">=0.2.0 <1"}}`,
		"pnpm-lock.yaml":                          "importers:\n  .:\n    devDependencies:\n      '@rightkit/ci':\n        specifier: workspace:*\n        version: link:packages/ci\n  packages/app:\n    dependencies:\n      '@rightkit/ci':\n        specifier: workspace:^\n        version: link:../ci\n      '@rightkit/logs':\n        specifier: ^0.1.6\n        version: link:../logs\n      '@rightkit/react-shell':\n        specifier: '>=0.2.0 <1'\n        version: link:../react-shell\n",
		"right-testflight/go.mod":                 "module github.com/bogusyogi/rightkit/right-testflight\nrequire github.com/bogusyogi/rightkit/r2-upload v0.1.0\n",
		"r2-upload/go.mod":                        "module github.com/bogusyogi/rightkit/r2-upload\n",
		"swift/RightKitSwift/native/Cargo.toml":   "[package]\nname = \"rightkit-engine-native\"\n[dependencies]\nrightkit-job-queue = { version = \"=0.3.2\", features = [\"ffi\"] }\nrightkit-daemon = \"0.2\"\n",
		"crates/rightkit-job-queue/Cargo.toml":    "[package]\nname = \"rightkit-job-queue\"\nversion = \"0.6.7\"\n",
		"Package.swift":                           "let package = Package(name: \"RightKitSwift\")\n",
		"swift/RightKitSwift/Package.swift":       "let package = Package(name: \"RightKitSwift\")\n",
		"swift/ios-app-template/project.yml":      "packages:\n  RightKitSwift:\n    url: https://github.com/bogusyogi/rightkit\n    exactVersion: 0.7.0\n",
		"swift/scraperight-ios-spike/project.yml": "packages:\n  RightKitSwift:\n    path: ../RightKitSwift\n",
	}
	files := map[string]bool{}
	for file := range docs {
		files[file] = true
	}
	return producerPins(repo.dir, files, func(file string) string { return docs[file] })
}

func TestProducerPinsRequiresCanonicalProducerAndVerifiedEdges(t *testing.T) {
	edges := []pin{
		{lock: "packages/app/package.json", kind: "npm", name: "@rightkit/logs", version: "0.1.6", direct: true},
		{lock: "packages/app/package.json", kind: "npm", name: "@rightkit/react-shell", version: ">=0.2.0 <1", source: "unsupported npm declaration", direct: true},
		{lock: "pnpm-lock.yaml", kind: "npm", name: "@rightkit/logs", version: "link:../logs", source: "link:../logs", direct: true},
		{lock: "pnpm-lock.yaml", kind: "npm", name: "@rightkit/react-shell", version: "link:../react-shell", source: "link:../react-shell", direct: true},
		{lock: "crates/a/Cargo.toml", kind: "crate", name: "rightkit-b", version: "1.0.0", source: "path dependency", direct: true},
		{lock: "pnpm-lock.yaml", kind: "npm", name: "@rightkit/ci", version: "link:../ci", source: "link:../ci", direct: true},
		{lock: "package.json", kind: "npm", name: "@rightkit/ci", version: "workspace:*", source: "unsupported npm declaration", direct: true},
	}
	for _, origin := range []string{"https://github.com/bogusyogi/rightkit.git", "git@github.com:Orthic-Labs/rightkit.git"} {
		classify := producerFixture(t, origin)
		for _, p := range edges {
			if why := classify(p); why == "" {
				t.Errorf("%s: verified edge not recognized: %#v", origin, p)
			}
		}
		for _, p := range []pin{
			{lock: "crates/escape/Cargo.toml", kind: "crate", name: "rightkit-b", source: "path dependency", direct: true},
			{lock: "crates/a/Cargo.toml", kind: "crate", name: "rightkit-wrong", source: "path dependency", direct: true},
			{lock: "crates/a/Cargo.toml", kind: "crate", name: "rightkit-b", version: "1.0.0", direct: true},
			{lock: "pnpm-lock.yaml", kind: "npm", name: "@rightkit/ci", version: "link:../../outside", source: "link:../../outside", direct: true},
			{lock: "other/Cargo.toml", kind: "crate", name: "rightkit-b", source: "path dependency", direct: true},
		} {
			if why := classify(p); why != "" {
				t.Errorf("unverified edge waived: %#v => %s", p, why)
			}
		}
	}
	foreign := producerFixture(t, "https://github.com/other/rightkit.git")
	for _, p := range edges {
		if why := foreign(p); why != "" {
			t.Errorf("foreign repository waived: %#v => %s", p, why)
		}
	}
}

func TestProducerPinsOnlyNamedBootstrapPairs(t *testing.T) {
	classify := producerFixture(t, "https://github.com/bogusyogi/rightkit.git")
	for _, p := range []pin{
		{lock: "swift/RightKitSwift/native/Cargo.toml", kind: "crate", name: "rightkit-daemon", version: "0.2", source: "non-exact Cargo requirement", direct: true},
		{lock: "right-testflight/go.mod", kind: "go", name: "github.com/bogusyogi/rightkit/r2-upload", version: "v0.1.0", direct: true},
		{lock: "swift/RightKitSwift/native/Cargo.toml", kind: "crate", name: "rightkit-job-queue", version: "0.3.2", direct: true},
		{lock: "swift/ios-app-template/project.yml", kind: "swift", name: "rightkit", version: "0.7.0", source: "https://github.com/bogusyogi/rightkit", direct: true},
	} {
		if why := classify(p); why == "" {
			t.Errorf("bootstrap not recognized: %#v", p)
		}
		p.lock = "apps/foreign/" + p.lock
		if why := classify(p); why != "" {
			t.Errorf("foreign bootstrap waived: %#v => %s", p, why)
		}
	}
	p := pin{lock: "swift/RightKitSwift/native/Cargo.toml", kind: "crate", name: "rightkit-job-queue", version: "0.3.3", direct: true}
	if why := classify(p); why != "" {
		t.Errorf("different ABI pin waived: %#v => %s", p, why)
	}
	if why := classify(pin{lock: "swift/scraperight-ios-spike/project.yml", kind: "swift", name: "rightkit", source: "path dependency", direct: true}); !strings.Contains(why, "source") {
		t.Errorf("local Swift example not recognized: %q", why)
	}
}
