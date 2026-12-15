//go:build !windows

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// L193 (interrupted installation): a toolchain installation that is cut off (the installer killed, as a machine
// restart or a timeout kills it) leaves the machine without the toolchain and the gate's lock free. The next
// requests, two consumers at once, find it missing and exactly one of them installs it again under the lock; no step
// installs. The installer here is the stand-in the first-round test uses; a real rustup needs the network and a
// Windows or macOS host (see the report).
func TestL193AnInterruptedInstallationIsRecoveredByExactlyOneInstallerUnderTheLock(t *testing.T) {
	b := newBox(t)
	tools := filepath.Join(b.tmp, "fake-rustup-bin")
	installs, started, release, marker := filepath.Join(b.tmp, "installs.log"), filepath.Join(b.tmp, "installer.pid"), filepath.Join(b.tmp, "release"), filepath.Join(b.tmp, "installed")
	partial, calls := filepath.Join(b.tmp, "partial"), filepath.Join(b.tmp, "free-calls.log")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) }) // an installer left waiting by a failed test is let go
	script := "#!/bin/sh\n" +
		"if [ -z \"${RUSTUP_AUTO_INSTALL+x}\" ]; then\n" +
		"  echo free >> " + calls + "\n" + // every ask made with rustup still free to install

		"  if [ ! -f " + marker + " ]; then\n" +
		"    echo installing >> " + installs + "\n" +
		"    if [ ! -f " + partial + " ]; then\n" + // the first installation is cut off part way
		"      touch " + partial + "; echo $$ > " + started + "\n" +
		"      while [ ! -f " + release + " ]; do sleep 0.1; done\n" +
		"    fi\n" +
		"    sleep 1; touch " + marker + "\n" +
		"  fi\n" +
		"elif [ ! -f " + marker + " ]; then echo 'toolchain 1.100.1 is not installed' >&2; exit 1; fi\n" +
		"echo 'rustc 1.100.1 (fixture)'\necho 'host: fixture'\n"
	if err := os.MkdirAll(tools, 0o755); err != nil || os.WriteFile(filepath.Join(tools, "rustc"), []byte(script), 0o755) != nil {
		t.Fatal("could not make the stand-in rustup")
	}
	b.env["PATH"] = tools + string(os.PathListSeparator) + b.env["PATH"]
	b.env["RUSTUP_HOME"] = filepath.Join(b.tmp, "rustup-home")
	delete(b.env, "RUSTUP_AUTO_INSTALL")

	second := filepath.Join(b.tmp, "repo2")
	consumer := func(dir string, in func(rel, text string), git func(args ...string)) {
		in("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
		in("app/a.txt", "1\n")
		in("gate.json", fmt.Sprintf(`{"checks":[{"id":"standard","standard":true},{"id":"env","cmd":%s,"reads":["app"]}],"workspaces":[{"id":"main","dir":"app","reads":["app"],"b":[%s]}]}`,
			q(stepCmd("envdump", b.ledger, dir, "RUSTUP_AUTO_INSTALL")), q(stepCmd("pass"))))
		git("add", "-A")
		git("commit", "-q", "-m", "a consumer pinning 1.100.1")
	}
	consumer("one", b.write, func(a ...string) { b.git(a...) })
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatal(err)
	}
	b.gitIn(second, "init", "-q")
	b.gitIn(second, "config", "user.email", "e2e@orthic.local")
	b.gitIn(second, "config", "user.name", "E2E")
	b.gitIn(second, "config", "commit.gpgsign", "false")
	consumer("two", func(rel, text string) {
		full := filepath.Join(second, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}, func(a ...string) { b.gitIn(second, a...) })
	b.startServices()

	// Round 1: the first installation starts, and is killed part way.
	type answer struct {
		code int
		text string
	}
	first := make(chan answer, 1)
	go func() {
		c, out, errOut := b.gateIn(b.repo, "run", "--to", "b")
		first <- answer{c, out + errOut}
	}()
	var pid int
	for deadline := time.Now().Add(60 * time.Second); pid == 0; time.Sleep(50 * time.Millisecond) {
		if raw, err := os.ReadFile(started); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		if time.Now().After(deadline) {
			t.Fatal("the installation never started")
		}
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("could not interrupt the installer: %v", err)
	}
	var cut answer
	select {
	case cut = <-first:
	case <-time.After(120 * time.Second):
		t.Fatal("the request did not end after its installer was killed: the lock is held for ever")
	}
	if _, err := os.Stat(marker); err == nil || cut.code == 0 {
		t.Fatalf("an interrupted installation was taken as done: %d %q", cut.code, cut.text)
	}

	// Round 2: two consumers ask at once. The lock was released, and exactly one installer runs again.
	var wg sync.WaitGroup
	answers, codes := make([]string, 2), make([]int, 2)
	for i, dir := range []string{b.repo, second} {
		wg.Add(1)
		go func(i int, dir string) {
			defer wg.Done()
			c, out, errOut := b.gateIn(dir, "run", "--to", "b")
			codes[i], answers[i] = c, out+errOut
		}(i, dir)
	}
	wg.Wait()
	for i := range answers {
		if codes[i] != 0 || strings.Contains(answers[i], "refused") {
			t.Fatalf("consumer %d after the interruption: %d\n%s", i+1, codes[i], answers[i])
		}
	}
	raw, _ := os.ReadFile(installs)
	free, _ := os.ReadFile(calls)
	if got := strings.Count(string(free), "free"); got != 2 {
		t.Fatalf("rustup was asked to install %d times after one cut-off installation, want the cut one and one recovery: %q", got, free)
	}
	if got := strings.Count(string(raw), "installing"); got != 2 {
		t.Fatalf("installers started: %d (want the cut one and exactly one recovery): %q", got, raw)
	}
	for _, ev := range b.ledgerEvents("env") {
		if env, _ := ev["env"].(map[string]any); env["RUSTUP_AUTO_INSTALL"] != "0" {
			t.Fatalf("a step was left free to install a toolchain: %v", ev)
		}
	}
	if len(b.ledgerEvents("env")) != 2 {
		t.Fatalf("both consumers' checks should have run: %v", b.ledgerEvents("env"))
	}
}
