package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// gate is a made-up Gate home, written as Gate writes it.
type gate struct {
	t    *testing.T
	home string
	n    int64
}

func newGate(t *testing.T) *gate {
	g := &gate{t: t, home: t.TempDir(), n: time.Now().Add(-time.Hour).UnixNano()}
	for _, name := range []string{"runs", "jobs", "cache", "results", "logs"} {
		g.put(name+"/.keep", "")
	}
	return g
}

func (g *gate) put(path, text string) {
	g.t.Helper()
	at := filepath.Join(g.home, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gate) json(path string, v any) {
	raw, _ := json.Marshal(v)
	g.put(path, string(raw))
}

type m map[string]any

func (g *gate) run(id, state string, more m) {
	r := m{"run_id": id, "state": state, "status": state, "commit": "c0ffee", "folder": "/w/shop", "route": "build", "pid": os.Getpid(), "started_at": "2026-12-25T01:00:00Z"}
	if state != "running" {
		r["finished_at"] = "2026-12-25T01:01:30Z"
	}
	for k, v := range more {
		r[k] = v
	}
	g.json("runs/"+id+".json", r)
}

func (g *gate) job(run, step, log string) string {
	g.n += int64(time.Second)
	id := fmt.Sprintf("%020d-abc123", g.n)
	g.put("jobs/"+id+"/run", run)
	g.put("jobs/"+id+"/01-"+strings.ReplaceAll(step, ":", "-")+".log", log)
	return id
}

func (g *gate) pass(job, step, crate string) {
	key := digest(job + step)
	g.json("cache/"+key[:2]+"/"+key+".json", m{"id": "repo/" + crate + "/" + step, "job": job, "status": "pass", "first_commit": "c0ffee", "seconds": 1.5})
}

func (g *gate) failed(tree, job, step, crate string) {
	g.json("results/repo/"+tree+"/test.json", m{"commit": "c0ffee", "outcomes": []m{{"log": g.home + "/jobs/" + job + "/01-" + strings.ReplaceAll(step, ":", "-") + ".log", "name": step, "status": "fail", "workspace": crate, "seconds": 2}}})
}

func (g *gate) ledger() string { return filepath.Join(g.t.TempDir(), "history.sqlite") }

func (g *gate) sync(db string) {
	g.t.Helper()
	if code, said := ask("sync", "--home", g.home, "--db", db); code != 0 {
		g.t.Fatal(said)
	}
}

func ask(args ...string) (int, string) {
	var out bytes.Buffer
	code := run(args, &out, &out)
	return code, out.String()
}

func one(t *testing.T, file, query string, args ...any) string {
	t.Helper()
	db, err := openToRead(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v sql.NullString
	if err := db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatal(query, err)
	}
	return v.String
}

func want(t *testing.T, file, expected, query string, args ...any) {
	t.Helper()
	if got := one(t, file, query, args...); got != expected {
		t.Errorf("%s %v\n got %q\nwant %q", query, args, got, expected)
	}
}

func sum(t *testing.T, file string) string {
	t.Helper()
	db, err := openToRead(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	text, err := contents(db)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// fingerprint is every file of a folder with its bytes and its time.
func fingerprint(t *testing.T, folder string) string {
	var all strings.Builder
	if err := filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path) // Windows lists a folder's older time until something opens the folder
		if err != nil {
			return err
		}
		raw := []byte{}
		if e.Type().IsRegular() {
			raw, _ = os.ReadFile(path)
		}
		fmt.Fprintln(&all, path, info.Mode(), info.ModTime().UnixNano(), digest(string(raw))[:12])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

const built = "$ cargo build -p shop --locked --release -vv\n" +
	"       Fresh adler2 v2.0.1\n" +
	"       Dirty shop v0.2.2 (/w/shop): the file `src/lib.rs` has changed (1.5s, 1m after last build at 1.2s)\n" +
	"   Compiling shop v0.2.2 (/w/shop)\n" +
	"     Running `/r/toolchains/1.100.1-aarch64-apple-darwin/bin/rustc --crate-name shop --edition=2021 src/lib.rs --crate-type lib --emit=dep-info,metadata,link -C opt-level=3 --cfg 'feature=\"fast\"' --cfg 'feature=\"big\"'`\n" +
	"     Running `/r/toolchains/1.100.1-aarch64-apple-darwin/bin/rustdoc --edition=2021 --crate-type lib --crate-name shop --test src/lib.rs`\n" +
	"    Finished `release` profile [optimized] target(s) in 1.18s\n"

const broken = "$ cargo test -p shop --locked --release\nrunning 1 test\ntest tests::sells ... FAILED\nerror: test failed, to rerun pass `--lib`\n"

func example(t *testing.T) (*gate, string, string) {
	g := newGate(t)
	g.run("run-a", "pass", nil)
	g.run("run-b", "fail", nil)
	g.run("run-c", "cancelled", m{"cancel_requested": true})
	good := g.job("run-a", "build:1", built)
	g.pass(good, "build:1", "shop")
	bad := g.job("run-b", "test:1", broken)
	g.failed("tree1", bad, "test:1", "shop")
	g.job("run-c", "build:1", "$ cargo build -p shop --release\n   Compiling shop v0.2.2 (/w/shop)\n")
	g.put("logs/builds.jsonl", `{"at": 1798174786.05, "commit": "c0ffee", "repo": "/w/shop", "status": "pass", "worked_seconds": 2.2, "in_line_seconds": 4}`+"\n")
	return g, good, bad
}

func TestReadingChangesNothingOfGateAndTheSecondTimeAddsNothing(t *testing.T) {
	g, good, _ := example(t)
	before, db := fingerprint(t, g.home), g.ledger()
	g.sync(db)
	first := sum(t, db)
	want(t, db, "pass", `select outcome from attempt where job = ?`, good)
	want(t, db, "big,fast|1.100.1-aarch64-apple-darwin|lib|path|0.2.2", `select u.features || '|' || toolchain || '|' || role || '|' || source || '|' || version from unit u join attempt a on a.id = u.attempt where job = ? and state = 'compiled'`, good)
	g.sync(db)
	g.sync(db)
	if sum(t, db) != first {
		t.Error("a second sync of the same records changed the ledger")
	}
	other := g.ledger()
	g.sync(other)
	if sum(t, other) != first {
		t.Error("the same records made another ledger")
	}
	if after := fingerprint(t, g.home); after != before {
		t.Errorf("Gate's folder was changed\n%s\n%s", before, after)
	}
}

func TestARetryThatPassesLeavesTheFailure(t *testing.T) {
	g, _, bad := example(t)
	db := g.ledger()
	g.sync(db)
	again := g.job("run-d", "test:1", "$ cargo test -p shop --release\ntest result: ok. 1 passed\n")
	g.pass(again, "test:1", "shop")
	g.json("results/repo/tree1/test.json", m{"commit": "c0ffee", "outcomes": []m{}}) // Gate replaces its result
	g.sync(db)
	want(t, db, "fail", `select outcome from attempt where job = ?`, bad)
	want(t, db, "pass", `select outcome from attempt where job = ?`, again)
	if _, said := ask("failures", "--db", db); !strings.Contains(said, "test tests::sells failed") || !strings.Contains(said, "yes") || strings.Contains(said, "flak") {
		t.Error(said)
	}
}

func TestWhatHasNoEndIsNeverGreen(t *testing.T) {
	g, _, _ := example(t)
	g.run("run-e", "running", nil)
	g.run("run-f", "running", m{"route": "remote", "pid": 1 << 22})
	job := g.job("run-e", "build:1", built)
	db := g.ledger()
	g.sync(db)
	want(t, db, "cancelled", `select outcome from run where run_id = 'run-c'`)
	want(t, db, "unknown", `select outcome from run where run_id = 'run-e'`)
	want(t, db, "unknown", `select outcome from attempt where job = ?`, job)
	want(t, db, "unknown", `select a.outcome from attempt a join run r on r.id = a.run where run_id = 'run-c'`)

	child := exec.Command(os.Args[0], "-test.run=^$")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	g.run("run-e", "running", m{"pid": child.Process.Pid})
	g.sync(db) // a home that was named may be another machine's: its processes are not looked for here
	want(t, db, "unknown", `select outcome from run where run_id = 'run-e'`)
	t.Setenv("GATE_HOME", g.home)
	if code, said := ask("sync", "--db", db); code != 0 {
		t.Fatal(said)
	}
	want(t, db, "interrupted", `select outcome from run where run_id = 'run-e'`)
	want(t, db, "unknown", `select outcome from run where run_id = 'run-f'`)
	want(t, db, "unknown", `select outcome from attempt where job = ?`, job)
}

func TestTwoRecordsThatDisagreeAreSetAsideAndTheFirstStands(t *testing.T) {
	g, good, _ := example(t)
	db := g.ledger()
	g.sync(db)
	g.run("run-b", "pass", m{"finished_at": "2026-12-25T02:00:00Z"})
	g.failed("tree2", good, "build:1", "shop")
	g.sync(db)
	g.sync(db)
	want(t, db, "fail", `select outcome from run where run_id = 'run-b'`)
	want(t, db, "pass", `select outcome from attempt where job = ?`, good)
	want(t, db, "2", `select count(*) from quarantine`)
	if _, said := ask("status", "--db", db); !strings.Contains(said, "ended as fail, and this says pass") {
		t.Error(said)
	}
	w, err := openToWrite(db)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, change := range []string{`update attempt set outcome = 'pass' where outcome = 'fail'`, `delete from attempt`, `update run set outcome = 'pass' where outcome = 'fail'`, `delete from run where outcome = 'fail'`} {
		if _, err := w.Exec(change); err == nil {
			t.Error("the ledger allowed: " + change)
		}
	}
}

func TestLinesStillBeingWrittenRotationAndRecordsThatCannotBeRead(t *testing.T) {
	g, _, _ := example(t)
	row := func(n int) string {
		return fmt.Sprintf(`{"at": %d, "commit": "c", "repo": "/w/shop", "status": "pass", "pad": "%s"}`, 1000+n, strings.Repeat("x", 300))
	}
	db := g.ledger()
	g.put("logs/builds.jsonl", row(1)+"\n"+row(2)[:40])
	g.sync(db)
	want(t, db, "1", `select count(*) from summary`)
	g.put("logs/builds.jsonl", row(1)+"\n"+row(2)+"\n{not json}\n"+row(3)+"\n")
	g.sync(db)
	want(t, db, "3", `select count(*) from summary`)
	want(t, db, "1", `select count(*) from quarantine`)
	g.put("logs/builds.jsonl", row(4)+"\n") // a new file in its place
	g.sync(db)
	want(t, db, "4", `select count(*) from summary`)
	want(t, db, "2", `select generation from cursor where path = 'logs/builds.jsonl'`)
	g.put("logs/builds.jsonl", row(1)+"\n"+row(2)+"\n"+row(3)+"\n") // the old one put back
	g.sync(db)
	want(t, db, "4", `select count(*) from summary`)

	g.put("runs/torn.json", `{"run_id": "torn", "sta`)
	g.put("jobs/no-time/01-build-1.log", "$ x\n")
	g.put("cache/zz/torn.json", "{")
	g.put("results/repo/tree9/build.json", "[")
	g.job("run-x", "build:1", "$ cargo build\n\xff\xfe\x00 error: \x80\n")
	g.sync(db)
	want(t, db, "5", `select count(*) from quarantine`)
	g.run("torn", "pass", nil) // it is whole now
	g.sync(db)
	want(t, db, "pass", `select outcome from run where run_id = 'torn'`)
}

func TestALogThatGrowsIsReadAgainUntilItsStepEnds(t *testing.T) {
	g := newGate(t)
	db := g.ledger()
	job := g.job("run-a", "build:1", "$ cargo build -p shop -vv\n   Compiling shop v0.2.2 (/w/shop)\n   Comp")
	g.sync(db)
	want(t, db, "0", `select complete from log_ref`)
	want(t, db, "1", `select count(*) from unit`)
	g.put("jobs/"+job+"/01-build-1.log", built)
	g.sync(db)
	want(t, db, "1", `select complete from log_ref`)
	want(t, db, "2", `select count(*) from unit`)
	g.pass(job, "build:1", "shop")
	g.sync(db)
	want(t, db, "pass|1", `select outcome || '|' || (select count(*) from attempt) from attempt`)
}

// The next sync may come days after one that saw a job half done.
func TestAJobSeenHalfDoneIsReadToItsEndDaysLater(t *testing.T) {
	g := newGate(t)
	db := g.ledger()
	job := g.job("run-a", "build:1", "$ cargo build -p shop -vv\n   Comp")
	g.sync(db)
	w, err := openToWrite(db)
	if err != nil {
		t.Fatal(err)
	}
	back := time.Now().Add(-90 * time.Hour)
	if _, err := w.Exec(`update origin set last_sync = ?`, back.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	g.put("jobs/"+job+"/01-build-1.log", built)
	g.put("jobs/"+job+"/02-test-1.log", broken)
	for _, name := range []string{"01-build-1.log", "02-test-1.log"} {
		if err := os.Chtimes(filepath.Join(g.home, "jobs", job, name), back, back.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	g.sync(db)
	want(t, db, "2|2", `select count(*) || '|' || (select count(*) from unit) from attempt`)
	want(t, db, "0", `select count(*) from log_ref where open = 1`)
}

func TestAFolderThatGainsAFileIsReadAgain(t *testing.T) {
	g, _, _ := example(t)
	g.run("run-e", "running", nil)
	good := g.job("run-e", "build:1", built)
	g.pass(good, "build:1", "shop")
	db := g.ledger()
	for n := range 5 {
		g.sync(db)
		g.put(fmt.Sprintf("jobs/%s/%02d-test-%d.log", good, n+2, n+1), "$ cargo test -p shop --release\n")
		g.pass(good, fmt.Sprintf("test:%d", n+1), "shop")
	}
	g.put("jobs/"+good+"/07-test-6.log", broken)
	g.run("run-e", "fail", nil) // the sync that reads its end reads its last files too
	g.sync(db)
	g.sync(db)
	want(t, db, "6|1", `select sum(outcome = 'pass') || '|' || sum(outcome = 'unknown') from attempt where job = ?`, good)
}

func TestNoSecretVariableOrArgumentIsKept(t *testing.T) {
	g := newGate(t)
	secrets := []string{"ghp_abcdefghijklmnopqrstuvwxyz012345", "hunter2secretvalue", "s3cr3t-in-url", "qv9Z8yXw7Vu6Ts5Rq4Po3Nm2Lk1Ji0HgFeDcBa98765", "query-token-value", "jane-doe", "argument-of-a-command", "sign-this-with-me", "value-of-a-variable"}
	job := g.job("run-a", "test:1", "$ DEPLOY=value-of-a-variable cargo test -p shop --argument-of-a-command=1\n"+
		"error: token "+secrets[0]+" password=hunter2secretvalue\n"+
		"error: cannot reach https://jane:s3cr3t-in-url@host/x?key=query-token-value\n"+
		"error: Authorization: Bearer "+secrets[3]+"\n"+
		"error: DEPLOY=value-of-a-variable is wrong in /Users/jane-doe/shop and C:\\Users\\jane-doe\\shop\n"+
		"error: SwiftCompile failed. Command line: cd x && swiftc --argument-of-a-command\n"+
		"error: process didn't exit successfully: `rustc --argument-of-a-command`\n"+
		"error: failed to run `codesign sign-this-with-me`\n")
	g.failed("tree1", job, "test:1", "shop")
	g.run("run-a", "fail", m{"args": []string{"--argument-of-a-command"}, "reason": "password=hunter2secretvalue"})
	db := g.ledger()
	g.sync(db)
	if one(t, db, `select excerpt from attempt`) == "" {
		t.Fatal("no excerpt")
	}
	for _, name := range []string{db, db + "-wal"} {
		raw, _ := os.ReadFile(name)
		for _, secret := range secrets {
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("%s is in %s\n%s", secret, filepath.Base(name), one(t, db, `select excerpt from attempt`))
			}
		}
	}
	g.job("run-a", "test:2", "$ x\n"+strings.Repeat("error: é is wrong here and there\n", 500))
	g.sync(db)
	want(t, db, "1", `select max(length(cast(excerpt as blob))) <= 2048 from attempt`)
}

func TestALinkThatLeadsOutIsNotFollowed(t *testing.T) {
	g, _, _ := example(t)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "00000000000000000009-far"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "00000000000000000009-far", "01-build-1.log"), []byte(built), 0o644); err != nil {
		t.Fatal(err)
	}
	link := func(to, at string) {
		at = filepath.Join(g.home, filepath.FromSlash(at))
		if runtime.GOOS == "windows" { // a junction needs no right of its own
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		} else if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(outside, "00000000000000000009-far"), "jobs/00000000000000000009-far")
	link(g.home, "jobs/00000000000000000008-loop")
	db := g.ledger()
	g.sync(db)
	want(t, db, "3", `select count(*) from attempt`)
	if err := os.Rename(filepath.Join(g.home, "jobs"), filepath.Join(g.home, "jobs-before")); err != nil {
		t.Fatal(err)
	}
	link(outside, "jobs")
	g.sync(db)
	want(t, db, "3", `select count(*) from attempt`)
	want(t, db, "1", `select count(*) from quarantine where path = 'jobs'`)
}

func TestALedgerThatIsLockedReadOnlyFullOrDamaged(t *testing.T) {
	g, _, _ := example(t)
	db := g.ledger()
	g.sync(db)
	whole := sum(t, db)
	for i := range 40 {
		job := g.job("run-z", "build:1", built+strings.Repeat(fmt.Sprintf("   Compiling dep%d v1.0.0\n", i), 5))
		g.pass(job, "build:1", "shop")
	}

	holder, err := openToWrite(db)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if code, said := ask("sync", "--home", g.home, "--db", db); code != 1 || !strings.Contains(said, "another sync is writing") || time.Since(began) > 10*time.Second {
		t.Error(code, said, time.Since(began))
	}
	if code, said := ask("status", "--db", db); code != 0 { // a reader does not wait for a writer
		t.Error(said)
	}
	_ = tx.Rollback()

	var pages int
	if err := holder.QueryRow("pragma page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(fmt.Sprintf("pragma max_page_count = %d", pages)); err != nil {
		t.Fatal(err)
	}
	if _, err := syncHome(holder, g.home, false); err == nil || !strings.Contains(plain(db, err).Error(), "full") {
		t.Error("a full disk was not told:", err)
	}
	holder.Close()
	if sum(t, db) != whole {
		t.Error("a sync that failed left a part of its rows")
	}
	g.sync(db)
	fresh := g.ledger()
	g.sync(fresh)
	if sum(t, db) != sum(t, fresh) {
		t.Error("the sync after a failure did not catch up")
	}

	if err := os.Chmod(db, 0o444); err != nil {
		t.Fatal(err)
	}
	g.job("run-z", "build:1", built)
	if os.Geteuid() != 0 {
		if code, said := ask("sync", "--home", g.home, "--db", db); code != 1 || !strings.Contains(said, "readonly") {
			t.Error("a read-only ledger:", code, said)
		}
	}
	_ = os.Chmod(db, 0o644)

	bad := filepath.Join(t.TempDir(), "bad.sqlite")
	if err := os.WriteFile(bad, bytes.Repeat([]byte("not a database "), 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, said := ask("sync", "--home", g.home, "--db", bad); code == 0 || !strings.Contains(said, "is damaged") {
		t.Error(code, said)
	}
	if code, said := ask("status", "--db", filepath.Join(t.TempDir(), "none.sqlite")); code != 2 || !strings.Contains(said, "run gate-ledger sync") {
		t.Error(code, said)
	}
}

// A sync that is killed leaves whole batches behind, and the next one ends with the same ledger as one that was never disturbed.
func TestASyncThatIsKilledGoesOnWhereItStopped(t *testing.T) {
	if home := os.Getenv("LEDGER_TEST_HOME"); home != "" {
		_, _ = ask("sync", "--home", home, "--db", os.Getenv("LEDGER_TEST_DB"))
		return
	}
	g := newGate(t)
	for i := range 3 * jobsAtOnce {
		job := g.job("run-a", "build:1", built+strings.Repeat(fmt.Sprintf("       Fresh dep%d v1.0.0\n", i), 20))
		g.pass(job, "build:1", "shop")
	}
	db := g.ledger()
	child := exec.Command(os.Args[0], "-test.run=^TestASyncThatIsKilledGoesOnWhereItStopped$")
	child.Env = append(os.Environ(), "LEDGER_TEST_HOME="+g.home, "LEDGER_TEST_DB="+db)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	for part := 0; part == 0; time.Sleep(time.Millisecond) {
		if r, err := openToRead(db); err == nil {
			_ = r.QueryRow(`select count(*) from attempt`).Scan(&part)
			r.Close()
		}
		if child.ProcessState != nil {
			break
		}
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	t.Log("rows when it was killed:", one(t, db, `select count(*) from attempt`))
	g.sync(db)
	fresh := g.ledger()
	g.sync(fresh)
	want(t, db, fmt.Sprint(3*jobsAtOnce), `select count(*) from attempt where outcome = 'pass'`)
	if sum(t, db) != sum(t, fresh) {
		t.Error("a sync that was killed left another ledger")
	}
}

func TestTheQueriesSayWhatIsKnownAndWhatIsNot(t *testing.T) {
	g, _, _ := example(t)
	g.job("run-a", "build:2", strings.ReplaceAll(built, `--cfg 'feature="big"'`, ""))
	db := g.ledger()
	g.sync(db)
	for _, c := range []struct {
		args []string
		says []string
	}{
		{[]string{"compare", "run-a", "run-b"}, []string{"90 s", "app build", "1 of 2 steps timed", "no step", "Phases overlap"}},
		{[]string{"misses", "run-a"}, []string{"a file has changed", "[big fast]", "[fast]", "0.2.2"}},
		{[]string{"trend", "shop"}, []string{"app build", "1.5 s", "test run"}},
		{[]string{"trend", "nobody"}, []string{"no step of nobody"}},
		{[]string{"failures", "--days", "3"}, []string{"test tests::sells failed", "no"}},
	} {
		code, said := ask(append(c.args, "--db", db)...)
		if code != 0 {
			t.Errorf("%v: %s", c.args, said)
		}
		for _, text := range c.says {
			if !strings.Contains(said, text) {
				t.Errorf("%v does not say %q:\n%s", c.args, text, said)
			}
		}
	}
	for _, args := range [][]string{{"compare", "run-", "run-b", "--db", db}, {"misses", "nothing", "--db", db}, {"nonsense"}, {"trend", "--db", db}, {"trend", "shop", "--days", "0"}} {
		if code, said := ask(args...); code == 0 {
			t.Errorf("%v was answered: %s", args, said)
		}
	}
}
