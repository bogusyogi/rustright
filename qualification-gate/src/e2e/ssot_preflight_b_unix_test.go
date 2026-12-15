//go:build !windows

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// L193: two real consumers (two repositories, one machine) that pin the same toolchain, which the machine does not
// yet have, raced to install it and one failed. Exactly one installer runs, under the machine's lock, and no step
// the gate runs is allowed to install.
func TestL193TwoConsumersOfOneMissingToolchainPinHaveExactlyOneInstaller(t *testing.T) {
	b := newBox(t)
	tools := filepath.Join(b.tmp, "fake-rustup-bin")
	installs, calls, marker := filepath.Join(b.tmp, "installs.log"), filepath.Join(b.tmp, "calls.log"), filepath.Join(b.tmp, "installed")
	script := "#!/bin/sh\necho \"auto=${RUSTUP_AUTO_INSTALL:-allowed}\" >> " + calls + "\n" +
		"if [ -z \"${RUSTUP_AUTO_INSTALL+x}\" ]; then\n  if [ ! -f " + marker + " ]; then echo installing >> " + installs + "; sleep 1; touch " + marker + "; fi\n" +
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
		cfg := fmt.Sprintf(`{"checks":[{"id":"standard","standard":true},{"id":"env","cmd":%s,"reads":["app"]}],"workspaces":[{"id":"main","dir":"app","reads":["app"],"b":[%s]}]}`,
			q(stepCmd("envdump", b.ledger, dir, "RUSTUP_AUTO_INSTALL")), q(stepCmd("pass")))
		in("gate.json", cfg)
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
	var wg sync.WaitGroup
	answers := make([]string, 2)
	codes := make([]int, 2)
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
			t.Fatalf("consumer %d: %d\n%s", i+1, codes[i], answers[i])
		}
	}
	raw, _ := os.ReadFile(installs)
	if got := strings.TrimSpace(string(raw)); got != "installing" {
		seen, _ := os.ReadFile(calls)
		t.Fatalf("the installer ran %d times, not once: %q; rustc was asked: %q; answers: %q", strings.Count(got, "installing"), got, seen, answers)
	}
	steps := b.ledgerEvents("env")
	if len(steps) != 2 {
		t.Fatalf("both consumers' checks should have run: %v", steps)
	}
	for _, ev := range steps {
		if env, _ := ev["env"].(map[string]any); env["RUSTUP_AUTO_INSTALL"] != "0" {
			t.Fatalf("a step was left free to install a toolchain: %v", ev)
		}
	}
}
