package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const pinProject = "packages:\n  RightKitSwift:\n    url: https://github.com/bogusyogi/rightkit\n    exactVersion: '0.13.2' # retain\n"
const pinGitTags = "003f1111 refs/tags/0.13.2\n003f2222 refs/tags/0.16.0\n"

func refreshConsumer(t *testing.T) *testRepo {
	t.Helper()
	t.Setenv("CI", "")
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GATE_HOME", filepath.Join(t.TempDir(), "gate"))
	root, reply := reposRoot, stagedJSON
	reposRoot = "any"
	t.Cleanup(func() { reposRoot, stagedJSON = root, reply })
	r := newRepo(t)
	r.write(".gate.toml", "exclude = [\"examples/old-app\"]\n[workspace.app]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"ios/project.yml\"]\nbuild = [\"echo built\"]\ntests = [\"echo tested\"]\n")
	r.write("ios/project.yml", pinProject)
	r.write("examples/old-app/Cargo.lock", cargoLock(appWants, crate("rightkit-ignored", "0.1.0")))
	r.write("testdata/package.json", "{\"dependencies\":{\"@rightkit/fixture\":\"0.1.0\"}}")
	r.commit()
	return r
}

func TestPinPreparationBeforeBuildOrExplicitLock(t *testing.T) {
	for _, how := range []string{"local build", "explicit lock"} {
		t.Run(how, func(t *testing.T) {
			registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags})
			r := refreshConsumer(t)
			r.write("unrelated.txt", "an ongoing edit\n")
			var reply M
			stagedJSON = &reply
			var code int
			if how == "local build" {
				code = cmdBuild(&parsed{pos: []string{r.dir}, val: map[string][]string{"workspace": {"app"}}, flag: map[string]bool{"json": true}})
			} else {
				code = cmdLock([]string{r.dir, "--rightkit", "--json"})
			}
			stagedJSON = nil
			if code != exitOK || str(reply, "status") != "pass" {
				t.Fatalf("exit %d: %v", code, reply)
			}
			want := strings.Replace(pinProject, "0.13.2", "0.16.0", 1)
			if got := readText(filepath.Join(r.dir, "ios", "project.yml")); got != want {
				t.Fatalf("got %q", got)
			}
			if r.git("diff", "--name-only", "HEAD") != "ios/project.yml" || readText(filepath.Join(r.dir, "unrelated.txt")) != "an ongoing edit\n" {
				t.Fatal("unexpected edits")
			}
			if how == "local build" {
				tree, err := diskTree(r.dir, 0)
				if err != nil || str(reply, "tree") != tree {
					t.Fatalf("not the refreshed tree: %v %v", reply, err)
				}
			}
			doc, ok := reply["pins"].(M)
			if !ok || str(doc, "status") != "current" || len(objs(doc["pins"])) != 1 {
				t.Fatalf("latest pins not proved: %#v", doc)
			}
		})
	}
}

func TestPinPreparationNeverChangesFrozenInputs(t *testing.T) {
	registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags})
	r := refreshConsumer(t)
	for _, how := range []string{"preflight", "commit", "package", "ci", "remote"} {
		args := &parsed{pos: []string{r.dir}, val: map[string][]string{"workspace": {"app"}}, flag: map[string]bool{"json": true}}
		var reply M
		stagedJSON = &reply
		var code int
		switch how {
		case "preflight":
			code = cmdPreflight(args)
		case "commit":
			args.val["commit"] = []string{r.git("rev-parse", "HEAD")}
			code = cmdBuild(args)
		case "package":
			args.val["to"] = []string{"package"}
			code = cmdBuild(args)
		default:
			code = runCI(args, how)
		}
		stagedJSON = nil
		if code != exitFailed || str(reply, "status") != "fail" || str(reply, "error") == "" || r.git("status", "--porcelain") != "" {
			t.Errorf("%s exit %d: %v", how, code, reply)
		}
	}
}

func TestPinPreparationStopsOnUnverifiedInputs(t *testing.T) {
	registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags})
	r := refreshConsumer(t)
	r.write("web/package.json", "{\"dependencies\":{\"@rightkit/theme\":\"0.1.0\"}}")
	r.commit()
	var reply M
	stagedJSON = &reply
	code := cmdBuild(&parsed{pos: []string{r.dir}, val: map[string][]string{"workspace": {"app"}}, flag: map[string]bool{"json": true}})
	if code != exitFailed || str(reply, "status") != "fail" || r.git("status", "--porcelain") != "" {
		t.Fatalf("exit %d: %v", code, reply)
	}
	key, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"preflight", "build", "test"} {
		if _, err := os.Stat(resultFile(key, r.git("rev-parse", "HEAD^{tree}"), phase)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s receipt", phase)
		}
	}
}

func TestPinManifestsEvenWhenLockIsMissing(t *testing.T) {
	registries(t, map[string]string{
		"bogusyogi/rightkit.git/info/refs": pinGitTags,
		"ri/gh/rightkit-shell":             "{\"vers\":\"0.9.8\",\"yanked\":false}\n{\"vers\":\"0.9.9\",\"yanked\":false}\n",
		"@rightkit%2ftheme":                "{\"dist-tags\":{\"latest\":\"0.4.0\"},\"versions\":{\"0.3.7\":{},\"0.4.0\":{}}}",
	})
	r := refreshConsumer(t)
	r.write("mac/Package.swift", "let x = [.package(url: \"https://github.com/bogusyogi/rightkit\", exact: \"0.13.2\")]")
	r.write("engine/Cargo.toml", "[dependencies]\nrightkit-shell = \"=0.9.8\"\n")
	r.write("web/package.json", "{\"dependencies\":{\"@rightkit/theme\":\"0.3.7\"}}")
	doc := checkPins(r.dir, r.commit())
	pins := objs(doc["pins"])
	if len(pins) != 4 {
		t.Fatalf("expected four real inputs, got %v", doc)
	}
	for _, p := range pins {
		if str(p, "status") != "behind" || p["direct"] != true {
			t.Fatalf("stale manifest not detected: %v", p)
		}
	}
}

func TestPinLockPreviewLeavesEverythingOnDisk(t *testing.T) {
	registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags})
	r := refreshConsumer(t)
	var reply M
	stagedJSON = &reply
	code := cmdLock([]string{r.dir, "--rightkit", "--dry-run", "--json"})
	if code != exitOK || str(reply, "status") != "pass" || reply["dry_run"] != true || readText(filepath.Join(r.dir, "ios", "project.yml")) != pinProject || !reflect.DeepEqual(reply["would_update"], []string{"ios/project.yml"}) || r.git("status", "--porcelain") != "" {
		t.Fatalf("preview exit %d, reply %v", code, reply)
	}
	if pins, _ := reply["pins"].(M); str(pins, "status") != "stale" {
		t.Fatal("a preview must not claim the checkout is current")
	}
}

func pinArchive(t *testing.T, name, version string) string {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	tarball := tar.NewWriter(z)
	for file, body := range map[string]string{
		"Cargo.toml": fmt.Sprintf("[package]\nname=%q\nversion=%q\nedition=\"2021\"\n", name, version),
		"src/lib.rs": "pub fn available() {}\n",
	} {
		if err := tarball.WriteHeader(&tar.Header{Name: name + "-" + version + "/" + file, Mode: 0644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarball.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestPinLockNativeCargoUpdatesDirectAndTransitiveTogether(t *testing.T) {
	if realTool("cargo") == "" {
		t.Skip("Cargo not installed")
	}
	registry := map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags}
	serve := registries(t, registry)
	registry["config.json"] = "{\"dl\":\"" + serve.URL + "/crates\"}"
	const shell = "rightkit-shell"
	const pill = "rightkit-pill"
	for _, v := range []string{"0.9.8", "0.9.9"} {
		for _, name := range []string{shell, pill} {
			deps := "[]"
			if name == shell {
				deps = "[{\"name\":\"" + pill + "\",\"req\":\"^0.9.8\",\"features\":[],\"optional\":false,\"default_features\":true,\"target\":null,\"kind\":\"normal\"}]"
			}
			payload := pinArchive(t, name, v)
			registry["crates/"+name+"/"+v+"/download"] = payload
			registry["ri/gh/"+name] += "{\"name\":\"" + name + "\",\"vers\":\"" + v + "\",\"deps\":" + deps + ",\"features\":{},\"yanked\":false,\"cksum\":\"" + sha256Hex([]byte(payload)) + "\"}\n"
		}
	}
	home := t.TempDir()
	t.Setenv("CARGO_HOME", home)
	t.Setenv("CARGO_NET_OFFLINE", "false")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[source.crates-io]\nreplace-with = 'test-index'\n[source.test-index]\nregistry = 'sparse+"+serve.URL+"/'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := refreshConsumer(t)
	r.write("engine/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\nrightkit-shell = \"=0.9.8\"\n")
	r.write("engine/src/lib.rs", "pub fn app() {}\n")
	old := func(name string) string {
		return crate(name, "0.9.8") + "checksum = \"" + sha256Hex([]byte(registry["crates/"+name+"/0.9.8/download"])) + "\"\n"
	}
	r.write("engine/Cargo.lock", cargoLock(appWants, old(shell)+"dependencies = [\n \"rightkit-pill\",\n]\n", old(pill)))
	r.commit()
	var reply M
	stagedJSON = &reply
	code := cmdLock([]string{r.dir, "--rightkit", "--json"})
	if code != exitOK {
		t.Fatalf("exit %d: %v", code, reply)
	}
	// A lockfile without its archives fails the immediately following
	// offline metadata check. Require the exact bytes in Cargo's own cache.
	for _, name := range []string{shell, pill} {
		files, err := filepath.Glob(filepath.Join(home, "registry", "cache", "*", name+"-0.9.9.crate"))
		if err != nil || len(files) != 1 || fileDigest(files[0]) != sha256Hex([]byte(registry["crates/"+name+"/0.9.9/download"])) {
			t.Errorf("missing verified offline archive for %s: %v %v", name, files, err)
		}
	}
	for _, f := range []string{"Cargo.toml", "Cargo.lock"} {
		body := readText(filepath.Join(r.dir, "engine", f))
		if strings.Contains(body, "0.9.8") || strings.Count(body, "0.9.9") != either(f == "Cargo.lock", 2, 1) {
			t.Fatalf("unexpected %s: %s", f, body)
		}
	}
}

func TestPinReleaseLocksRequireThePublishedCommit(t *testing.T) {
	const url = "https://github.com/bogusyogi/rightkit"
	const ver = "0.16.0"
	good := strings.Repeat("2", 40)
	says := published{offered: []string{ver}, complete: true, revisions: map[string]string{ver: good}}
	for _, rev := range []string{good, strings.Repeat("3", 40), ""} {
		for file, body := range map[string]string{
			"Package.resolved": "{\"version\":3,\"pins\":[{\"identity\":\"rightkit\",\"location\":\"" + url + "\",\"state\":{\"version\":\"" + ver + "\",\"revision\":\"" + rev + "\"}}]}",
			"Cargo.lock":       "[[package]]\nname = \"rightkit-mesh-ffi\"\nversion = \"0.1.0\"\nsource = \"git+" + url + "?tag=" + ver + "#" + rev + "\"\n",
		} {
			pins := lockedPins(file, body)
			if len(pins) != 1 {
				t.Fatalf("%s: missed %v", file, pins)
			}
			if row := judgePin(pins[0], says); (row["status"] == "current") != (rev == good) {
				t.Errorf("%s revision %q: %v", file, rev, row)
			}
			if row := judgePin(pins[0], published{offered: []string{ver}}); row["status"] == "current" {
				t.Errorf("%s accepted without tag proof", file)
			}
		}
	}
}

func TestPinReleaseFamiliesUseTheCorrectPublishedTag(t *testing.T) {
	old, latest := "trw-2.12.3-rk1", "trw-2.12.3-rk2"
	makeTag := func(n, tag string) string { return "004f" + strings.Repeat(n, 40) + " refs/tags/" + tag + "\n" }
	registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": makeTag("2", "0.16.0") + makeTag("3", old) + makeTag("4", latest) + makeTag("5", latest+"^{}")})
	r := refreshConsumer(t)
	cfg := "[patch.crates-io]\ntauri-runtime-wry = { git = \"https://github.com/bogusyogi/rightkit\", tag = \"" + old + "\" }\n"
	lock := "[[package]]\nname = \"tauri-runtime-wry\"\nversion = \"2.12.3\"\nsource = \"git+https://github.com/bogusyogi/rightkit?tag=" + old + "#" + strings.Repeat("3", 40) + "\"\n"
	r.write("Cargo.toml", cfg)
	r.write("Cargo.lock", lock)
	doc := checkPins(r.dir, r.commit())
	if len(objs(doc["pins"])) != 3 {
		t.Fatalf("missing tag: %v", doc)
	}
	for _, row := range objs(doc["pins"]) {
		want, hash := "0.16.0", "2"
		if row["name"] == "tauri-runtime-wry" {
			want, hash = latest, "5"
		}
		if row["status"] != "behind" || row["latest"] != want || row["latest_revision"] != strings.Repeat(hash, 40) {
			t.Errorf("mixed release lines %v", row)
		}
	}
	if text, err := refreshCargoDeclarations("Cargo.toml", cfg, map[string]string{"tauri-runtime-wry": latest}); err != nil || text != strings.ReplaceAll(cfg, old, latest) {
		t.Errorf("could not move the patch %q %v", text, err)
	}
}

func TestPinRetryWhenAReleaseLandsDuringResolution(t *testing.T) {
	for _, changing := range []bool{false, true} {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := requests.Add(1)
			if !changing && n > 2 {
				n = 2
			}
			fmt.Fprint(w, pinGitTags)
			for i := int32(2); i <= n; i++ {
				fmt.Fprintf(w, "003f3333 refs/tags/0.16.%d\n", i)
			}
		}))
		before := swiftHost
		swiftHost = srv.URL + "/"
		r := refreshConsumer(t)
		var reply M
		stagedJSON = &reply
		code := cmdLock([]string{r.dir, "--rightkit", "--json"})
		stagedJSON = nil
		swiftHost = before
		srv.Close()
		got := readText(filepath.Join(r.dir, "ios", "project.yml"))
		if changing {
			if code != exitFailed || got != pinProject || requests.Load() > 5 {
				t.Errorf("moving target left edits or looped: %d, %q", code, got)
			}
		} else if code != exitOK || got != strings.Replace(pinProject, "0.13.2", "0.16.2", 1) {
			t.Errorf("new release not picked up: %d %v", code, reply)
		}
	}
}

func TestPinRefreshRollbackPreservesConcurrentEdit(t *testing.T) {
	r := refreshConsumer(t)
	r.write("z.txt", "other writer\n")
	sha := r.commit()
	u := pinPlan{run: &stageRun{repo: r.dir, sha: sha}, deadline: now() + 10,
		files:  map[string]bool{"ios/project.yml": true, "z.txt": true},
		before: map[string]string{"ios/project.yml": pinProject, "z.txt": "earlier content\n"},
		after:  map[string]string{"ios/project.yml": "changed\n", "z.txt": "changed\n"}}
	if _, err := u.apply(&parsed{}); err == nil || !strings.Contains(err.Error(), "z.txt changed during refresh") {
		t.Fatalf("missing conflict: %v", err)
	}
	if got := r.git("status", "--porcelain"); got != "" {
		t.Fatalf("not restored: %s", got)
	}
}

func TestPinRetiredPublisherStopsWithRemovalAdvice(t *testing.T) {
	r := refreshConsumer(t)
	r.write("package.json", "{\"devDependencies\":{\"@rightkit/release\":\"0.6.121\"}}")
	registries(t, map[string]string{"bogusyogi/rightkit.git/info/refs": pinGitTags,
		"@rightkit%2frelease": "{\"dist-tags\":{\"latest\":\"0.6.121\"},\"versions\":{\"0.6.121\":{}}}"})
	doc := checkPins(r.dir, r.commit())
	if statuses(doc)["@rightkit/release 0.6.121"] != "retired" || !strings.Contains(strings.Join(pinLines(doc), "\n"), "remove") {
		t.Fatalf("old publisher retained: %v", doc)
	}
}

func TestPinCurrentLockRepairsARecentExactAgeSelector(t *testing.T) {
	for _, age := range []time.Duration{time.Hour, 48 * time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			date := time.Now().Add(-age).UTC().Format(time.RFC3339)
			registries(t, map[string]string{
				"bogusyogi/rightkit.git/info/refs": pinGitTags,
				"@rightkit%2freact-shell":          fmt.Sprintf(`{"dist-tags":{"latest":"0.9.6"},"versions":{"0.9.6":{}},"modified":"%s","time":{"0.9.6":"%s"}}`, date, date),
			})
			r := refreshConsumer(t)
			r.write("ios/project.yml", strings.Replace(pinProject, "0.13.2", "0.16.0", 1))
			work := "minimumReleaseAgeExclude:\n  - '@rightkit/react-shell@0.8.1'\ntrustPolicy: no-downgrade\n"
			manifest := `{"dependencies":{"@rightkit/react-shell":"0.9.6"}}`
			lock := "lockfileVersion: '9.0'\npackages:\n  '@rightkit/react-shell@0.9.6':\n    resolution: {integrity: x}\n"
			r.write("hub/package.json", manifest)
			r.write("hub/pnpm-lock.yaml", lock)
			r.write("hub/pnpm-workspace.yaml", work)
			r.commit()
			var reply M
			stagedJSON = &reply
			cmd := func(preview bool) M {
				t.Helper()
				reply = nil
				args := []string{r.dir, "--rightkit", "--json"}
				if preview {
					args = append(args, "--dry-run")
				}
				if code := cmdLock(args); code != exitOK || str(reply, "status") != "pass" {
					t.Fatalf("exit %d: %v", code, reply)
				}
				return reply
			}
			want := work
			if age < 24*time.Hour {
				want = strings.Replace(work, "0.8.1'", "0.8.1 || 0.9.6'", 1)
			}
			preview := cmd(true)
			edits, typed := preview["would_update"].([]string)
			if !typed || (want != work && !reflect.DeepEqual(edits, []string{"hub/pnpm-workspace.yaml"})) || (want == work && len(edits) != 0) || r.git("status", "--porcelain") != "" {
				t.Fatalf("incorrect age preview or unexpected edits: %v", preview)
			}
			cmd(false)
			if readText(filepath.Join(r.dir, "hub/pnpm-workspace.yaml")) != want || readText(filepath.Join(r.dir, "hub/pnpm-lock.yaml")) != lock || readText(filepath.Join(r.dir, "hub/package.json")) != manifest {
				t.Fatal("age update changed the wrong files")
			}
			if files, ok := cmd(true)["would_update"].([]string); !ok || len(files) != 0 {
				t.Fatal("age update was not idempotent")
			}
		})
	}
}
