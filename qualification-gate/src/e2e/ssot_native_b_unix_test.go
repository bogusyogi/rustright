//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// L194: the gate's home and the machine's cache are reached below a link (macOS's /var is one), and a compile
// writes into a folder that is not made yet. The same accepted path, and the escaping ones, must be judged as they
// are without the link: a path not made yet resolves through the folders above it.
func TestL194APathBelowALinkNotMadeYetIsJudgedAsItIs(t *testing.T) {
	b := newBox(t)
	link := func(name string) string {
		real, alias := filepath.Join(b.tmp, "real-"+name), filepath.Join(b.tmp, "alias-"+name)
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, alias); err != nil {
			t.Fatal(err)
		}
		return alias
	}
	b.home = link("home")
	b.env["GATE_HOME"] = b.home
	b.pinFloor("pass")
	cache := link("cache")
	b.env["XDG_CACHE_HOME"], b.env["LOCALAPPDATA"] = cache, cache
	ssotNativeBInstall(t, b)
	doc := func(out string) string {
		return ssotNativeBRustdoc() + ` --crate-name small --edition 2021 --crate-type lib small.rs --out-dir ` + out
	}
	ssotNativeBConfig(b, stepCmd("pass"))
	b.commit("a first step, to learn the gate's target folder")
	b.startServices()
	code, first := ssotNativeBAttempt(t, b)
	target, _ := first["target"].(string)
	if code != 0 || !strings.HasPrefix(target, b.home) {
		t.Fatalf("the target should be reached below the link %s: %d %v", b.home, code, first)
	}

	// Accepted: a folder of the release profile's documentation that does not exist yet, named through the link.
	made := filepath.Join(target, "doc", "not", "made", "yet")
	ssotNativeBConfig(b, doc(`"`+made+`"`))
	b.commit("documentation into a folder not made yet")
	if code, ok := ssotNativeBAttempt(t, b); code != 0 || ok["status"] != "pass" || !exists(filepath.Join(made, "small", "index.html")) {
		t.Fatalf("a path not made yet below a link: %d %v\n%s", code, ok["status"], ssotNativeBLastTail(ok))
	}

	// Escaping: through the link, then up out of the target folder, into a folder that is not made yet either.
	for _, arm := range []struct{ name, out, said string }{
		{"up out of the target", filepath.Join(target, "doc", "..", "..", "escaped", "child"), "this documentation is written outside the gate's target and build folders"},
		{"another profile", filepath.Join(target, "debug", "not", "made"), "only the release profile is built, and this compile is in the 'debug' profile"},
	} {
		ssotNativeBConfig(b, doc(`"`+arm.out+`"`))
		b.commit("documentation " + arm.name)
		code, bad := ssotNativeBAttempt(t, b)
		if code != 1 || bad["status"] != "fail" || !strings.Contains(ssotNativeBLastTail(bad), "gate: refused: "+arm.said) {
			t.Fatalf("%s: %d %v\n%s", arm.name, code, bad["status"], ssotNativeBLastTail(bad))
		}
		if exists(filepath.Clean(arm.out)) {
			t.Fatalf("%s: written to %s", arm.name, arm.out)
		}
	}
}
