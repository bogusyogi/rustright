package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitBatchTestsSelectsLocalPackageAndKeepsNativeMetadata(t *testing.T) {
	root := t.TempDir()
	artifact := func(name string) M {
		dir := filepath.Join(root, "crates", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := filepath.Join(dir, "Cargo.toml")
		if err := os.WriteFile(manifest, []byte("[package]\nname = \""+name+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		path := filepath.ToSlash(dir)
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		u := url.URL{Scheme: "file", Path: path, Fragment: name + "@0.1.0"}
		exe := filepath.Join(root, name)
		if err := os.WriteFile(exe, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		return M{"reason": "compiler-artifact", "package_id": "path+" + u.String(), "manifest_path": manifest,
			"executable": exe, "profile": M{"test": true}, "target": M{"name": name, "kind": []string{"lib"}, "doctest": true}}
	}
	a, b := artifact("first"), artifact("second")
	lines := func(rows ...M) string {
		var out strings.Builder
		for _, row := range rows {
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			out.Write(data)
			out.WriteByte('\n')
		}
		return out.String()
	}
	log := filepath.Join(root, "batch.log")
	dest := filepath.Join(root, "first.log")
	script := M{"reason": "build-script-executed", "package_id": "registry+https://example.invalid/#dependency@1.2.3", "linked_paths": []string{"native=/lib"}}
	done := M{"reason": "build-finished", "success": true}
	if err := os.WriteFile(log, []byte(lines(script, M{"reason": "build-script-executed", "package_id": b["package_id"], "linked_paths": []string{"native=/other"}}, a, b, done)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := splitBatchTests(log, root, dest, "first", map[string]string{"normal,build,dev:dependency v1.2.3": ""}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !strings.Contains(string(got), "build-script-executed") || !strings.Contains(string(got), "first@0.1.0") ||
		strings.Contains(string(got), "second@0.1.0") || !strings.Contains(string(got), "build-finished") {
		t.Errorf("incorrect selected transcript: %v %s", err, got)
	}
	if err := os.WriteFile(filepath.Join(root, "first"), []byte("replaced"), 0o755); err != nil {
		t.Fatal(err)
	}
	retained, err := filepath.Glob(filepath.Join(root, "gate-*-first"))
	if err != nil || len(retained) != 1 {
		t.Fatalf("missing retained executable: %v %v", retained, err)
	}
	content, err := os.ReadFile(retained[0])
	if err != nil || string(content) != "first" {
		t.Fatalf("retained executable changed: %v %s", err, content)
	}
	parent := filepath.Join(root, "products")
	staging := filepath.Join(parent, "staged")
	src := filepath.Join(staging, "triple", "release", "deps", "first.so")
	if err := os.MkdirAll(filepath.Dir(src), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("product"), 0644); err != nil {
		t.Fatal(err)
	}
	a["filenames"] = []string{src}
	if err := os.WriteFile(log, []byte(lines(a, done)), 0644); err != nil {
		t.Fatal(err)
	}
	if distributeBuild(log, root, staging, parent, []string{"first"})["first"] == "" || readText(filepath.Join(parent, "first", "triple", "release", "deps", "first.so")) != "product" {
		t.Error("nested output missing")
	}
	for _, rows := range [][]M{{a}, {a, {"reason": "build-finished", "success": false}}, {b, done}, {a, done, done}} {
		if err := os.WriteFile(log, []byte(lines(rows...)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := splitBatchTests(log, root, dest, "first", map[string]string{"normal,build,dev:dependency v1.2.3": ""}); err == nil {
			t.Fatalf("accepted incomplete or failed batch: %v", rows)
		}
	}
}

func TestBatchNativeSuffixAndWarmUpgrade(t *testing.T) {
	dir := t.TempDir()
	const producer = "cargo test --release --no-run --tests"
	p, _ := parseCargoTest(producer)
	for _, name := range []string{"shell-abc", "shell-abc.exe", "shell-def.EXE"} {
		src := filepath.Join(dir, name)
		if err := writeBytes(src, []byte(name)); err != nil {
			t.Fatal(err)
		}
		hash := fileDigest(src)
		kept, err := retainBatchExecutable(src)
		if err != nil || filepath.Dir(kept) != dir || filepath.Ext(kept) != filepath.Ext(src) || fileDigest(kept) != hash {
			t.Fatalf("native program %q retained as %q: %v", src, kept, err)
		}
		check := func(path string, want bool) {
			t.Helper()
			set := testSet{Exes: []testExe{{Exe: path}}, Hashes: map[string]string{path: hash}}
			if err := writeJSON(testExesFile(dir), map[string]testSet{p.key(): set}); err != nil {
				t.Fatal(err)
			}
			if testExesKept(dir, producer, true) != want {
				t.Fatalf("unexpected reuse of %s, want %v", path, want)
			}
		}
		check(kept, true)
		ext := filepath.Ext(src)
		legacy := strings.TrimSuffix(src, ext) + ".gate-" + hash + ext
		if err := copyFile(src, legacy); err != nil {
			t.Fatal(err)
		}
		check(legacy, ext != "")
	}
}
