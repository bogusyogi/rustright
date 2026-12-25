package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bogusyogi/rightkit/rundb"
	"github.com/bogusyogi/rightkit/rundb/store"
	"github.com/bogusyogi/rightkit/rundb/store/storetest"
)

// TestTheSharedSuite runs what every product with such a database must pass (A8), on Gate homes that mean what its inputs say.
func TestTheSharedSuite(t *testing.T) {
	storetest.Run(t, storetest.Subject{
		New: func(folder string) *store.Store {
			at := ledger(options{db: filepath.Join(folder, "ledger", "history.sqlite")}, io.Discard)
			at.Fill = func(_ context.Context, db *sql.DB) error { // as the home of this machine's Gate, whose processes may be looked for
				_, err := syncHome(db, filepath.Join(folder, "home"), true)
				return err
			}
			return at
		},
		Feed: feed,
		Facts: func(ctx context.Context, db *sql.DB) (f storetest.Facts, err error) {
			err = db.QueryRowContext(ctx, `with problem as (select crate, step, max(asked) as last from attempt where outcome = 'fail' group by crate, step),
				told as (select exists (select 1 from attempt b where b.crate = p.crate and b.step = p.step and b.outcome = 'pass' and b.asked > p.last) as later from problem p)
				select (select count(*) from run), (select count(*) from run where outcome = 'pass'), (select count(*) from run where outcome = 'fail'), (select count(*) from run where outcome = 'interrupted'),
				(select count(*) from run where outcome = 'unknown'), (select count(*) from told where not later), (select count(*) from told where later), (select count(*) from quarantine)`).
				Scan(&f.Runs, &f.Passed, &f.Failed, &f.Interrupted, &f.Open, &f.OpenProblems, &f.Recovered, &f.Quarantined)
			return f, err
		},
		Dump: func(_ context.Context, db *sql.DB) (string, error) { // a home is named after its folder, and the suite has more than one
			all, err := contents(db)
			if err == nil {
				err = each(db, func(row []string) { all = strings.ReplaceAll(all, row[0], "the home") }, `select name from origin`)
			}
			return all, err
		},
	})
}

// feed writes an input of the suite as Gate would have left it. Gate keeps one file for a run, with its end in it, and the logs of its steps.
func feed(t *testing.T, folder string, what storetest.Input) {
	t.Helper()
	g := &gate{t: t, home: filepath.Join(folder, "home")}
	for _, name := range []string{"runs", "jobs", "cache", "results", "logs"} {
		g.put(name+"/.keep", "")
	}
	step := func(run string, second int64, log string) string { // a job of its own time: which came first counts
		g.n = 1767323045e9 + (second-1)*1e9
		job, at := g.job(run, "test:1", log), time.Unix(0, g.n+1e9)
		if err := os.Chtimes(filepath.Join(g.home, "jobs", job, "01-test-1.log"), at, at); err != nil {
			t.Fatal(err)
		}
		return job
	}
	const crate, ok = "check", "$ cargo test -p check --release\ntest result: ok. 1 passed\n"
	rows := filepath.Join("logs", "builds.jsonl")
	switch what {
	case storetest.Failure:
		var end storetest.Ended
		if err := json.Unmarshal(storetest.Records(what)[1].Data, &end); err != nil {
			t.Fatal(err)
		}
		g.run("r1", "fail", nil)
		g.failed("tree1", step("r1", 0, "$ cargo test -p check --release\nerror: "+end.Says+"\n"), "test:1", crate)
	case storetest.Pass:
		g.run("r2", "pass", nil)
		g.pass(step("r2", 10, ok), "test:1", crate)
	case storetest.EndFirst: // the run's own file, before any log of it
		g.run("r3", "pass", nil)
	case storetest.StartLater:
		step("r3", 20, ok)
	case storetest.Conflict: // another result of the same step
		jobs, err := filepath.Glob(filepath.Join(g.home, "jobs", "0*"))
		if err != nil || len(jobs) != 1 {
			t.Fatal(jobs, err)
		}
		g.json("results/repo/tree2/test.json", m{"commit": "c0ffee", "outcomes": []m{{"log": filepath.ToSlash(jobs[0]) + "/01-test-1.log", "name": "test:1", "status": "pass", "workspace": crate}}})
	case storetest.Cut:
		g.run("r4", "pass", nil)
		g.run("r5", "running", m{"pid": 0})
		g.put(rows, `{"at": 30, "commit": "c", "repo": "/w/shop", "status": "pass"}`+"\n"+`{"at": 33, "commit": "c", "rep`)
	case storetest.CutRest:
		g.run("r5", "pass", nil)
		g.put(rows, `{"at": 30, "commit": "c", "repo": "/w/shop", "status": "pass"}`+"\n"+`{"at": 33, "commit": "c", "repo": "/w/shop", "status": "pass"}`+"\n")
	case storetest.Rotated:
		g.run("r6", "pass", nil)
		g.put(rows, `{"at": 41, "commit": "d", "repo": "/w/shop", "status": "pass"}`+"\n")
	case storetest.Interrupted:
		child := exec.Command("git", "--version")
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		g.run("r7", "running", m{"pid": child.Process.Pid})
	case storetest.Unended:
		g.run("r8", "running", m{"pid": 0})
	case storetest.Near:
		g.run("r9", "pass", nil)
		g.run("r10", "pass", nil)
	default:
		t.Fatalf("no Gate home is known for %q", what)
	}
}

// Everything the shared module holds is held there alone: no file here has its own redaction, signature, opening or process check.
func TestNoSecondCopyOfTheSharedModule(t *testing.T) {
	if rundb.Redact("password=hunter2") != "password=***" || rundb.CommandName([]string{"cargo", "test", "--release"}) != "cargo test" {
		t.Fatal("the shared module does not do what this ledger takes from it")
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		if match, _ := filepath.Match("*_test.go", name); match {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, own := range []string{"modernc.org/sqlite", "sql.Open(", "crypto/sha256", "journal_mode", "FindProcess", "password"} {
			if strings.Contains(string(raw), own) {
				t.Errorf("%s has %q of its own", name, own)
			}
		}
	}
}
