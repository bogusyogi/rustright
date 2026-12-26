package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M16B: a command that cannot run at all ends 127 and says why, whether it is refused before a shell or its program is missing (run.go:142, 163).
func TestM16BCommandsThatCannotRunEndWith127(t *testing.T) {
	isolatedGate(t)
	for _, c := range []struct{ name, cmd, why string }{
		{"not plain words", "echo a; echo b", "not plain words"}, // a ';' is shell syntax: command.Words refuses it, so it is not run at all
		{"no such program", "no-such-program-m16b", "could not start"},
	} {
		logPath := filepath.Join(t.TempDir(), "step.log")
		code, _, timedOut := runLogged(c.cmd, true, t.TempDir(), stepEnv(nil), logPath, 30)
		if log := readFileP134(logPath); code != 127 || timedOut || !strings.Contains(log, c.why) {
			t.Errorf("%s: exit %d, timed out %v, log %q: want exit 127 and %q", c.name, code, timedOut, log, c.why)
		}
	}
}

// M16B: a step whose owner record cannot be written does not start, and its log says why (run.go:155, 157).
func TestM16BAStepWhoseOwnerRecordFailsSaysWhy(t *testing.T) {
	isolatedGate(t)
	saved := stepsFile
	t.Cleanup(func() { stepsFile = saved })
	stepsFile = filepath.Join(t.TempDir(), "no-such-folder", "run.steps")
	logPath := filepath.Join(t.TempDir(), "step.log")
	code, _, _ := runLogged("echo started", false, t.TempDir(), stepEnv(nil), logPath, 30)
	if log := readFileP134(logPath); code != 127 || !strings.Contains(log, "owner record could not be written") {
		t.Errorf("exit %d, log %q: want exit 127 and the reason in the log", code, log)
	}
}

// M16B: a log that cannot be opened is named on stderr, and is neither a timeout nor a missing tool (run.go:127, 128).
func TestM16BALogThatCannotBeOpenedIsNamed(t *testing.T) {
	isolatedGate(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-folder")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	t.Cleanup(func() { os.Stderr = saved })
	os.Stderr = stderr
	code, _, timedOut := runLogged("echo x", false, dir, stepEnv(nil), filepath.Join(file, "step.log"), 30)
	os.Stderr = saved
	_ = stderr.Close()
	said, _ := os.ReadFile(stderr.Name())
	if code != exitFailed || timedOut || !strings.Contains(string(said), "cannot be opened") {
		t.Errorf("exit %d, timed out %v, stderr %q: want exit %d, not timed out, and the log named", code, timedOut, said, exitFailed)
	}
}

// M16B: recordLine writes its line, and reports a line that cannot be written (run.go:104).
func TestM16BRecordLineWritesItsLineOrSaysItCould(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "run.steps")
	if err := recordLine(file, "pending"); err != nil {
		t.Fatal(err)
	}
	if raw := readFileP134(file); raw != "pending\n" {
		t.Errorf("the line was not written: the file holds %q", raw)
	}
	if err := recordLine(filepath.Join(dir, "no-such-folder", "run.steps"), "pending"); err == nil {
		t.Error("a line that could not be written was reported as written")
	}
}

// M16B: a cancel is recorded in the run's record with who asked for it, so the child sees it before its next step (detach.go:44-52).
func TestM16BNoteCancelRecordsWhoAskedForTheStop(t *testing.T) {
	isolatedGate(t)
	const id = "m16b-note"
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": 0}); err != nil {
		t.Fatal(err)
	}
	noteCancel(id, "the test")
	if rec := readJSON(detachFile(id)); rec["cancel_requested"] != true || rec["cancelled_by"] != "the test" {
		t.Errorf("the record says cancel_requested %v, cancelled_by %v: want true and the asker named", rec["cancel_requested"], rec["cancelled_by"])
	}
}

// M16B: a run id that is no run's is not found, and is not reported ended (folder.go:341).
func TestM16BAnUnknownRunIsNotFound(t *testing.T) {
	isolatedGate(t)
	if found, ended := cancelHeld("m16b-unknown"); found || ended {
		t.Errorf("an id that is no run's was found %v and ended %v", found, ended)
	}
}

// M16B: a refused compile is a red exit of 1, and any other exit is kept (broker.go:888).
func TestM16BARefusedCompileIsARedExitOfOne(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "step.log")
	if err := os.WriteFile(logPath, []byte("gate: Rust is compiled only by cargo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := refusedExit(0, logPath); got != 1 {
		t.Errorf("a refused compile with exit 0 became %d, want 1", got)
	}
	if got := refusedExit(3, logPath); got != 3 {
		t.Errorf("exit 3 became %d, want 3", got)
	}
}

// M16B: a shared folder that is away is named by the disk check, not passed over (util.go:322).
func TestM16BAGoneSharedFolderIsNamedByTheDiskCheck(t *testing.T) {
	isolatedGate(t)
	saved := sharedRoot
	t.Cleanup(func() { sharedRoot = saved })
	sharedRoot = func() (string, error) { return "", errors.New("the shared folder is away") }
	if said := diskShort(); !strings.Contains(said, "the shared folder is away") {
		t.Errorf("the disk check said %q: want the shared folder named", said)
	}
}

// M16B: with no record of the home, the home is the account's folder (util.go:78, 79).
func TestM16BHomeIsTheAccountsFolderWithNoRecord(t *testing.T) {
	account := accountHome()
	if account == "" {
		t.Skip("this machine has no account home to compare with")
	}
	t.Setenv("GATE_HOME", "")
	saved := readHomeRecord
	t.Cleanup(func() {
		readHomeRecord = saved
		homeMemo.Lock()
		homeMemo.key, homeMemo.value = "", ""
		homeMemo.Unlock()
	})
	readHomeRecord = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	homeMemo.Lock()
	homeMemo.key, homeMemo.value = "", ""
	homeMemo.Unlock()
	want, err := filepath.Abs(filepath.Join(account, ".simple-gate"))
	if err != nil {
		t.Fatal(err)
	}
	if got := home(); got != want {
		t.Errorf("home is %q with no record: want the account's folder %q", got, want)
	}
}

// M16B: the account's record names the home, and only when there is an account (util.go:49).
func TestM16BARecordNamesTheHomeForAnAccount(t *testing.T) {
	if accountHome() == "" {
		t.Skip("this machine has no account home to read a record for")
	}
	want := t.TempDir()
	raw, err := json.Marshal(M{"home": want})
	if err != nil {
		t.Fatal(err)
	}
	saved := readHomeRecord
	t.Cleanup(func() { readHomeRecord = saved })
	readHomeRecord = func(string) ([]byte, error) { return raw, nil }
	if got := recordedHome(); got != want {
		t.Errorf("the record names %q, the gate reads %q", want, got)
	}
}
