package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRustFingerprintBindsSelectedBinaryBehindUnchangedRustupProxy(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	bin, selectedDir := t.TempDir(), t.TempDir()
	suffix := either(runtime.GOOS == "windows", ".cmd", "")
	selected := filepath.Join(selectedDir, "rustc"+suffix)
	testTool := func(comment string) {
		writeFakeTool(t, selectedDir, "rustc", "# "+comment+"\nprintf 'same selected rustc -vV\\n'\n", "@rem "+comment+"\r\n@echo same selected rustc -vV\r\n")
	}
	writeFakeTool(t, bin, "rustup",
		"case \"$0\" in */rustc) exec \""+selected+"\" \"$@\";; esac\n[ \"$*\" = 'which rustc' ] || exit 91\nprintf '%s\\n' '"+selected+"'\n",
		"@if /i \"%~n0\"==\"rustc\" (call \""+selected+"\" %* & exit /b)\r\n@if not \"%*\"==\"which rustc\" exit /b 91\r\n@echo "+selected+"\r\n")
	proxy := filepath.Join(bin, "rustc"+suffix)
	if err := os.Link(filepath.Join(bin, "rustup"+suffix), proxy); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	testTool("first binary")
	before := fileDigest(proxy)
	check := func() string {
		c := &Config{}
		value := c.fingerprint(exec.Command("rustc", "-vV"), bin, stepEnv(nil).list())
		if !strings.HasPrefix(value, "0:same selected rustc -vV") {
			t.Fatalf("fixture did not get the selected compiler's version response: %q", value)
		}
		return value
	}
	initial := check()
	if got := check(); got != initial {
		t.Fatalf("unchanged native compiler identity moved: %q vs %q", got, initial)
	}
	actual := fileDigest(selected)
	testTool("different selected binary, same version")
	if fileDigest(selected) == actual || fileDigest(proxy) != before {
		t.Fatal("fixture must replace only the underlying same-path binary")
	}
	if got := check(); got == initial {
		t.Errorf("stable proxy was wrongly accepted as the compiler identity: %q", got)
	}
}
