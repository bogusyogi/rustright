package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreflightQueueMustNotStartAnExpiredCheck(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo, logs := t.TempDir(), t.TempDir()
	item := &planItem{check: &Check{ID: "late", Dir: ".", Cmd: "echo fixture"}}
	log := filepath.Join(logs, "late.log")
	got := runCheck(repo, item, logs, stepEnv(nil), now()-1)
	// runLogged writes the command transcript unconditionally before trying the
	// process, so this detects dispatch even if a slow host kills it instantly.
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("an expired check must not be dispatched or replace its log; stat=%v outcome=%+v", err, got)
	}
	if got.code == 0 || !got.timedOut {
		t.Fatalf("an expired check must not produce passing evidence: %+v", got)
	}
	const previous = "earlier attempt: retained for diagnosis\n"
	if err := os.WriteFile(log, []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	got = runCheck(repo, item, logs, stepEnv(nil), now()-1)
	if got.code != 124 || !got.timedOut || got.logPath != "" || readText(log) != previous {
		t.Fatalf("an undispatched expired check must not discard or attach an earlier attempt's log: outcome=%+v log=%q", got, readText(log))
	}
	// Explicit positive control: this command is normally executable here.
	got = runCheck(repo, item, logs, stepEnv(nil), now()+10)
	if got.code != 0 || got.timedOut || readText(log) == "" {
		t.Fatalf("control: a check with remaining time should run and log: %+v", got)
	}
}
