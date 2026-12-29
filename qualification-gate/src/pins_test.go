package main

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPinAdmissionSkipsEmptyAndSharesLiveLookups(t *testing.T) {
	var requests atomic.Int32
	arrived := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var latest atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n > 4 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if n%2 == 0 {
			close(arrived[(n-1)/2])
		}
		// Both distinct sources must start before either answers.
		select {
		case <-arrived[(n-1)/2]:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"vers":"1.0.0","yanked":false}`+"\n")
		if latest.Load() {
			fmt.Fprint(w, `{"vers":"1.0.1","yanked":false}`+"\n")
		}
	}))
	defer server.Close()
	previous := cratesIndex
	cratesIndex = server.URL + "/"
	defer func() { cratesIndex = previous }()
	r := newRepo(t)
	r.write("Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n")
	if doc := checkPins(r.dir, r.commit()); str(doc, "status") != "current" || requests.Load() != 0 {
		t.Fatalf("no consumer pins: %v, requests %d", doc, requests.Load())
	}
	for _, file := range []string{"a/Cargo.lock", "b/Cargo.lock"} {
		r.write(file, cargoLock(appWants, crate("rightkit-one", "1.0.0"), crate("rightkit-two", "1.0.0")))
	}
	sha := r.commit()
	if doc := checkPins(r.dir, sha); str(doc, "status") != "current" || requests.Load() != 2 {
		t.Fatalf("two sources in two locks: %v, requests %d", doc, requests.Load())
	}
	latest.Store(true)
	// A new admission must observe the new release.
	if doc := checkPins(r.dir, sha); str(doc, "status") != "stale" || requests.Load() != 4 {
		t.Fatalf("fresh admission: %v, requests %d", doc, requests.Load())
	}
}

// registries answers as crates.io, npm and GitHub do, from what it is given: a path and its body.
func registries(t *testing.T, bodies map[string]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[strings.TrimPrefix(r.URL.EscapedPath(), "/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	}))
	crates, npm, swift, wait := cratesIndex, npmRegistry, swiftHost, pinsWait
	cratesIndex, npmRegistry, swiftHost = server.URL+"/", server.URL+"/", server.URL+"/"
	t.Cleanup(func() {
		server.Close()
		cratesIndex, npmRegistry, swiftHost, pinsWait = crates, npm, swift, wait
	})
	return server
}

const cratesSource = "source = \"registry+https://github.com/rust-lang/crates.io-index\"\n"

func cargoLock(packages ...string) string {
	return "version = 4\n\n[[package]]\n" + strings.Join(packages, "\n[[package]]\n")
}

func crate(name, version string) string {
	return fmt.Sprintf("name = %q\nversion = %q\n%s", name, version, cratesSource)
}

const appWants = "name = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"rightkit-shell\",\n]\n"

func statuses(doc M) map[string]string {
	out := map[string]string{}
	for _, row := range objs(doc["pins"]) {
		out[str(row, "name")+" "+str(row, "locked")] = str(row, "status")
	}
	return out
}

// The clock measures integer nanoseconds. Adding the serialized seconds can
// put a completion one floating-point step past an identical end time.
func pinCompletionFits(discovery, elapsed, seconds float64) bool {
	ns := func(s float64) int64 { return int64(math.Round(s * 1e9)) }
	return ns(elapsed) > 0 && ns(discovery)+ns(elapsed) <= ns(seconds)
}

func TestPinTimingBoundary(t *testing.T) {
	if !pinCompletionFits(0.0156271, 0.0227092, 0.0383363) ||
		pinCompletionFits(0.0156271, 0.022709201, 0.0383363) ||
		pinCompletionFits(0.0156271, 0, 0.0383363) {
		t.Fatal("registry completion must be positive and within the measured interval")
	}
}

func TestPinsOfEverySourceAreComparedWithWhatIsPublished(t *testing.T) {
	registries(t, map[string]string{
		"ri/gh/rightkit-shell":             `{"vers":"0.9.8","yanked":false}` + "\n" + `{"vers":"0.9.9","yanked":false}` + "\n" + `{"vers":"0.10.0-rc.1","yanked":false}` + "\n",
		"ri/gh/rightkit-pill":              `{"vers":"0.4.0","yanked":true}` + "\n" + `{"vers":"0.4.1","yanked":false}` + "\n",
		"ri/gh/rightkit-early":             `{"vers":"0.2.0-rc.2","yanked":false}` + "\n" + `{"vers":"0.2.0-rc.10","yanked":false}` + "\n",
		"@rightkit%2ftheme":                `{"dist-tags":{"latest":"0.4.0"},"versions":{"0.3.7":{},"0.3.9":{},"0.4.0":{},"0.5.0":{}}}`,
		"@rightkit%2ftauri":                `{"dist-tags":{"latest":"0.4.10"},"versions":{"0.4.9":{"deprecated":"broken"},"0.4.10":{}}}`,
		"bogusyogi/rightkit.git/info/refs": "003f1111 refs/tags/0.13.2\n003f2222 refs/tags/0.16.0\n003f2222 refs/tags/0.16.0^{}\n003f3333 refs/tags/v0.2-old\n",
	})
	r := newRepo(t)
	r.write("app/Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.8"), crate("rightkit-pill", "0.4.0"), crate("rightkit-early", "0.2.0-rc.2"),
		crate("serde", "1.0.0"), "name = \"rightkit-fork\"\nversion = \"0.1.0\"\nsource = \"git+https://example.com/fork#abc\"\n", "name = \"rightkit-own\"\nversion = \"0.1.0\"\n"))
	r.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    dependencies:\n      '@rightkit/theme':\n        specifier: 0.4.0\n        version: 0.4.0(react@19.3.1)\n"+
		"\npackages:\n\n  '@rightkit/theme@0.4.0':\n    resolution: {integrity: x}\n\n  '@rightkit/theme@0.3.7':\n    resolution: {integrity: x}\n\n  '@rightkit/tauri@0.4.9':\n    resolution: {integrity: x}\n"+
		"\n  '@rightkit/local@file:../local':\n    resolution: {directory: ../local}\n\nsnapshots:\n\n  '@rightkit/theme@0.4.0(react@19.3.1)': {}\n")
	r.write("mac/Package.resolved", `{"pins":[{"identity":"rightkit","kind":"remoteSourceControl","location":"https://github.com/bogusyogi/rightkit.git","state":{"revision":"c6","version":"0.13.2"}},{"identity":"other","location":"x","state":{"version":"1.0.0"}}],"version":3}`)
	doc := checkPins(r.dir, r.commit())
	timings, ok := doc["registry_seconds"].(map[string]float64)
	seconds, _ := doc["seconds"].(float64)
	discovery, _ := doc["discovery_seconds"].(float64)
	if !ok || len(timings) != 3 || discovery <= 0 || seconds < discovery {
		t.Fatalf("no timing for the three publication sources: %v, discovery %fs, total %fs", timings, discovery, seconds)
	}
	for _, source := range []string{"crate", "npm", "swift"} {
		if !pinCompletionFits(discovery, timings[source], seconds) {
			t.Errorf("%s completion outside the registry interval: %v, discovery %v, total %v", source, timings, discovery, seconds)
		}
	}
	want := map[string]string{"rightkit-shell 0.9.8": "behind", "rightkit-pill 0.4.0": "withdrawn", "rightkit-early 0.2.0-rc.2": "behind", "rightkit-fork 0.1.0": "other-source",
		"@rightkit/theme 0.4.0": "current", "@rightkit/theme 0.3.7": "behind", "@rightkit/tauri 0.4.9": "withdrawn", "@rightkit/local file:../local": "other-source", "rightkit 0.13.2": "behind"}
	if got := statuses(doc); !reflect.DeepEqual(got, want) || str(doc, "status") != "stale" {
		t.Fatalf("got %v %v\nwant %v", doc["status"], got, want)
	}
	text := strings.Join(pinLines(doc), "\n")
	for _, line := range []string{
		"Blocked: 8 of 9 RightKit pins need updates",
		"app/Cargo.lock: rightkit-shell 0.9.8, newest is 0.9.9\n", // asked for by the app, and no pre-release offered to a release
		"rightkit-pill 0.4.0 was WITHDRAWN, newest is 0.4.1 (another package asks for it)",
		"rightkit-early 0.2.0-rc.2, newest is 0.2.0-rc.10 (another",                  // ten is after two
		"@rightkit/theme 0.3.7, newest is 0.4.0 (different release series) (another", // 0.5.0 is not npm's latest yet
		"mac/Package.resolved: rightkit 0.13.2, newest is 0.16.0 (different release series)",
	} {
		if !strings.Contains(text+"\n", line) {
			t.Errorf("missing %q in\n%s", line, text)
		}
	}
	if strings.Contains(text, "serde") || strings.Contains(text, "rightkit-own") {
		t.Errorf("a package that is not RightKit's, or is the repository's own, was judged:\n%s", text)
	}
}

func TestFreshPinsAreSaidToBeFreshAndNoPinsSayNothing(t *testing.T) {
	registries(t, map[string]string{"ri/gh/rightkit-shell": `{"vers":"0.9.9","yanked":false}` + "\n"})
	r := newRepo(t)
	r.write("a.txt", "x\n")
	if lines := pinLines(checkPins(r.dir, r.commit())); len(lines) != 0 {
		t.Fatalf("a repository with no RightKit package heard %q", lines)
	}
	r.write("Cargo.lock", strings.ReplaceAll(cargoLock(appWants, crate("rightkit-shell", "0.9.9")), "\n", "\r\n"))
	if lines := pinLines(checkPins(r.dir, r.commit())); !slices.Equal(lines, []string{"All 1 RightKit pins match their sources"}) {
		t.Fatalf("got %q", lines)
	}
}

func TestAnUnreachableRegistryIsNeverCurrent(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.9"), crate("rightkit-gone", "0.1.0")))
	sha := r.commit()
	server := registries(t, map[string]string{"ri/gh/rightkit-shell": `{"vers":"0.9.9","yanked":false}` + "\n"})
	doc := checkPins(r.dir, sha)
	if got := statuses(doc); got["rightkit-gone 0.1.0"] != "not-checked" || got["rightkit-shell 0.9.9"] != "current" || str(doc, "status") != "not-checked" {
		t.Fatalf("a package the registry does not know: %v", doc)
	}
	server.Close()
	doc = checkPins(r.dir, sha)
	if text := strings.Join(pinLines(doc), "\n"); str(doc, "status") != "not-checked" || !strings.HasPrefix(text, "NOT checked: 2 of 2 RightKit packages") || strings.Contains(text, "newest published") {
		t.Fatalf("offline: %v\n%s", doc["status"], text)
	}
	silent, err := net.Listen("tcp", "127.0.0.1:0") // takes the call and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	cratesIndex, pinsWait = "http://"+silent.Addr().String()+"/", 200*time.Millisecond
	began := time.Now()
	if doc = checkPins(r.dir, sha); str(doc, "status") != "not-checked" || time.Since(began) > 5*time.Second {
		t.Fatalf("a silent registry: %v after %v", doc["status"], time.Since(began))
	}
}

// A preflight whose checks are all stored still asks the registries, and its stored record says nothing of the pins.
func TestAStoredPreflightAsksForThePinsAgain(t *testing.T) {
	bodies := map[string]string{"ri/gh/rightkit-shell": `{"vers":"0.9.8","yanked":false}` + "\n"}
	registries(t, bodies)
	r := newRepo(t)
	r.write("Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.8")))
	run := &stageRun{repo: r.dir, sha: r.commit(), rkey: "pins", tree: "tree", preflight: M{"status": "pass"}, cfg: &Config{}}
	says := func() M {
		run.pins = nil
		admitted := run.admitPins()
		file := filepath.Join(t.TempDir(), "out.json")
		out, err := os.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		before := os.Stdout
		os.Stdout = out
		code := run.reportPreflight(&parsed{flag: map[string]bool{"json": true}})
		os.Stdout = before
		out.Close()
		pins, _ := readJSON(file)["pins"].(M)
		if code != either(admitted, exitOK, exitFailed) || run.preflight["pins"] != nil {
			t.Fatalf("an old pin must block admission and stay out of the stored record: exit %d, %v", code, run.preflight)
		}
		return pins
	}
	if doc := says(); str(doc, "status") != "current" {
		t.Fatalf("first: %v", doc)
	}
	bodies["ri/gh/rightkit-shell"] += `{"vers":"0.9.9","yanked":false}` + "\n"
	if doc := says(); str(doc, "status") != "stale" {
		t.Fatalf("a version published since was not seen: %v", doc)
	}
}

func TestPinFailureReachesStderrBeforeProducingAnything(t *testing.T) {
	bodies := map[string]string{"ri/gh/rightkit-shell": "{\"vers\":\"0.9.8\",\"yanked\":false}\n{\"vers\":\"0.9.9\",\"yanked\":false}\n"}
	registries(t, bodies)
	r := newRepo(t)
	r.write("Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.8")))
	file := filepath.Join(t.TempDir(), "warnings")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	before := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = before; f.Close() }()
	run := &stageRun{repo: r.dir, sha: r.commit()}
	if run.admitPins() {
		t.Fatal("stale pin admitted")
	}
	warned := func() int { raw, _ := os.ReadFile(file); return strings.Count(string(raw), "rightkit-shell") }
	for end := time.Now().Add(3 * time.Second); warned() == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	early := warned()
	pins := run.pins
	if early != 1 || warned() != 1 || str(pins, "status") != "stale" {
		t.Fatalf("warnings before final reply=%d, total=%d, pins=%v", early, warned(), pins)
	}
}
