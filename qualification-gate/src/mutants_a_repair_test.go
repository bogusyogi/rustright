package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each test below kills one break of commit 8a3dfa3 in cli.go, config.go or classa.go (the list unnoticed-1of3.md, #52 to #103).

// #52: gate doctor prints a FAIL line only for a shim that was found. With the condition inverted it printed an empty FAIL line.
func TestMutantsDoctorPrintsNoEmptyFailure(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = write
	text := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(read)
		text <- string(out)
	}()
	cmdDoctor(nil)
	os.Stdout = saved
	_ = write.Close()
	for _, line := range strings.Split(<-text, "\n") {
		if strings.TrimSpace(line) == "FAIL" {
			t.Errorf("doctor printed a FAIL line with no text: %q", line)
		}
	}
}

// #61: installing into a folder that cannot be made is an error, not a copy that installed nothing.
func TestMutantsInstallSelfReportsAFolderThatCannotBeMade(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused, err := installSelf(filepath.Join(file, "gate"))
	if err == nil {
		t.Errorf("installSelf into a folder that is a file returned no error (refused %q)", refused)
	}
}

// #70: staging a copy whose folder cannot be made is an error.
func TestMutantsStageBinaryNeedsItsFolder(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tmp, err := stageBinary(src, filepath.Join(file, "gate")); err == nil {
		t.Errorf("a copy into a folder that is a file was staged as %q with no error", tmp)
	}
}

// #79: codesign's refusal of a file it cannot verify is a problem named as one. (On a system without codesign the command fails
// to start, and that is a problem too.)
func TestMutantsCodesignRefusesAnUnsignedFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := codesignProblem(file); got == "" {
		t.Errorf("an unsigned file was given no problem")
	}
}

// #91: codesign is quiet only when it is asked to verify or display; a codesign command that asks for neither is not quiet.
func TestMutantsQuietSignerOnlyForVerifyAndDisplay(t *testing.T) {
	if quietSigner([]string{"codesign", "--remove-signature", "x"}) {
		t.Errorf("codesign --remove-signature was taken as a quiet check")
	}
	if !quietSigner([]string{"codesign", "--verify", "x"}) {
		t.Errorf("codesign --verify was not taken as a quiet check")
	}
}

// #103: a gh api call with a field and no method is a POST, so it writes a release; the same call with a GET is not one.
func TestMutantsFieldMeansPostForAReleaseWrite(t *testing.T) {
	if !ghWritesRelease([]string{"gh", "api", "repos/o/r/releases", "-f", "tag_name=v1"}) {
		t.Errorf("a field on a release call, with no method, was not taken as a POST")
	}
	if ghWritesRelease([]string{"gh", "api", "repos/o/r/releases"}) {
		t.Errorf("a GET of releases was taken as a write")
	}
}
