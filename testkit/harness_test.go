package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

type M = map[string]any

// Rig owns mutable state only. Executables and the Go compiler cache belong to
// the run. Constructing a rig never starts a daemon or chooses parallelism.
type Rig struct {
	T                                        *testing.T
	Root, Repo, Home, CargoHome, Ledger, Bin string
	Env                                      map[string]string
	Door                                     *packagedDoor
	NativeTools                              string
	procs                                    []*exec.Cmd
	logs                                     []*os.File
}

func TestMain(m *testing.M) {
	managed := os.Getenv("RR_RUN_DIR") == ""
	if managed {
		if err := prepareManaged(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	for _, key := range []string{"RR_GATE_BIN", "RR_GATE_ALT_BIN", "RR_PROBE_BIN", "RR_RUN_DIR"} {
		if os.Getenv(key) == "" {
			fmt.Fprintf(os.Stderr, "%s is missing; use go run ./cmd/qualify -repo PATH\n", key)
			os.Exit(2)
		}
	}
	for _, pair := range [][2]string{{"RR_GATE_BIN", "RR_GATE_SHA256"}, {"RR_GATE_ALT_BIN", "RR_GATE_ALT_SHA256"}, {"RR_PROBE_BIN", "RR_PROBE_SHA256"}} {
		raw, err := os.ReadFile(os.Getenv(pair[0]))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		digest := sha256.Sum256(raw)
		if want := os.Getenv(pair[1]); want != "" && hex.EncodeToString(digest[:]) != want {
			fmt.Fprintf(os.Stderr, "%s differs from the runner's candidate identity\n", pair[0])
			os.Exit(2)
		}
	}
	var err error
	qualifiedDoor, err = preparePackagedDoor()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := m.Run()
	if qualifiedDoor != nil {
		if err := qualifiedDoor.verifyPackage(); err != nil {
			fmt.Fprintln(os.Stderr, "packaged entry changed during qualification:", err)
			code = 1
		}
	}
	// The only directory removed here is the disposable directory created
	// by prepareManaged. Preserve logs and failed fixtures on any failure.
	if managed && code == 0 {
		if err := os.RemoveAll(os.Getenv("RR_RUN_DIR")); err != nil {
			fmt.Fprintln(os.Stderr, "managed fixture cleanup:", err)
			code = 1
		}
	}
	os.Exit(code)
}

func GatePath() string    { return os.Getenv("RR_GATE_BIN") }
func GateAltPath() string { return os.Getenv("RR_GATE_ALT_BIN") }
func ProbePath() string   { return os.Getenv("RR_PROBE_BIN") }
func GoVersion() string {
	if v := os.Getenv("RR_GO_VERSION"); v != "" {
		if !strings.HasPrefix(v, "go") {
			v = "go" + v
		}
		return v
	}
	out, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func RequireLane(t *testing.T, lane string) {
	t.Helper()
	for _, selected := range strings.Split(os.Getenv("RR_LANES"), ",") {
		if selected == lane || selected == "all" {
			return
		}
	}
	t.Skip("lane excluded explicitly: " + lane)
}

func RequireCargo(t *testing.T) {
	t.Helper()
	RequireLane(t, "native")
	for _, name := range []string{"cargo", "rustc", "rustdoc"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("required native prerequisite %s unavailable: %v", name, err)
		}
	}
}

func NewRig(t *testing.T, state string) *Rig {
	t.Helper()
	return newRig(t, state, false)
}

func newRig(t *testing.T, state string, native bool) *Rig {
	t.Helper()
	start := time.Now()
	parent := filepath.Join(os.Getenv("RR_RUN_DIR"), "fixtures")
	if err := os.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(parent, "case-")
	if err != nil {
		t.Fatal(err)
	}
	r := &Rig{T: t, Root: root, Repo: filepath.Join(root, "repo"), Home: filepath.Join(root, "gate"),
		CargoHome: filepath.Join(root, "cargo"), Ledger: filepath.Join(root, "events.jsonl"), Bin: GatePath(), Env: map[string]string{}}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			r.Env[k] = v
		}
	}
	if native {
		// Native jobs share one managed build directory across repositories.
		r.Home = filepath.Join(os.Getenv("RR_RUN_DIR"), "native-gate")
		r.Door = qualifiedDoor
	}
	originalHome := r.Env["HOME"]
	for k := range r.Env {
		if strings.HasPrefix(k, "GATE_") || strings.HasPrefix(k, "CARGO_PROFILE_") || k == "RUSTC_WRAPPER" || k == "CARGO_BUILD_RUSTC_WRAPPER" {
			delete(r.Env, k)
		}
	}
	// These are declared fixture assumptions, not fabricated cached successes.
	r.Env["GATE_HOME"] = r.Home
	r.Env["CARGO_HOME"] = r.CargoHome
	r.Env["CARGO_NET_OFFLINE"] = "true"
	r.Env["GATE_TEST_LEDGER"] = r.Ledger
	r.Env["GATE_DISK_FLOOR_MB"] = "128"
	r.Env["GATE_UNKNOWN_MEMORY_SHARE"] = "0.01"
	r.Env["GATE_CORE_SHARE"] = strconv.FormatFloat(1.01/float64(runtime.NumCPU()), 'f', 8, 64)
	r.Env["HOME"] = filepath.Join(root, "user")
	r.Env["USERPROFILE"] = r.Env["HOME"]
	// Every journey owns one isolated account cache on every platform. Its
	// native clients and second gate home inherit this same environment.
	r.Env["LOCALAPPDATA"] = filepath.Join(root, "cache")
	r.Env["XDG_CACHE_HOME"] = filepath.Join(root, "cache")
	r.Env["GIT_CONFIG_NOSYSTEM"] = "1"
	r.Env["GIT_CONFIG_GLOBAL"] = filepath.Join(root, "gitconfig")
	r.Env["GIT_AUTHOR_NAME"], r.Env["GIT_COMMITTER_NAME"] = "RustRight E2E", "RustRight E2E"
	r.Env["GIT_AUTHOR_EMAIL"], r.Env["GIT_COMMITTER_EMAIL"] = "e2e@invalid.example", "e2e@invalid.example"
	r.Env["GOTOOLCHAIN"] = "local"
	r.Env["GOPROXY"] = "off"
	r.Env["GOWORK"] = "off"
	if r.Env["RUSTUP_HOME"] == "" && originalHome != "" {
		r.Env["RUSTUP_HOME"] = filepath.Join(originalHome, ".rustup")
	}
	for _, p := range []string{r.Repo, r.Home, r.CargoHome, r.Env["HOME"], r.Env["LOCALAPPDATA"]} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(r.Env["GIT_CONFIG_GLOBAL"], []byte("[commit]\n\tgpgsign = false\n[tag]\n\tgpgsign = false\n[core]\n\tautocrlf = false\n"), 0644); err != nil {
		t.Fatal(err)
	}
	switch state {
	case "empty":
	case "admitted":
		raw, err := os.ReadFile(ProbePath())
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(raw)
		pin, _ := json.Marshal(M{"cmd": []string{ProbePath(), "pass"}, "sha256": []string{hex.EncodeToString(hash[:])}})
		if err := os.WriteFile(filepath.Join(r.Home, "floor.json"), pin, 0644); err != nil {
			t.Fatal(err)
		}
		for _, stage := range []string{"setup", "b", "build", "test", "package"} {
			key, _ := json.Marshal([]string{stage})
			sum := sha256.Sum256(key)
			dir := filepath.Join(r.Home, "cache", "times")
			_ = os.MkdirAll(dir, 0755)
			if err := os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), []byte("{\"seconds\":1}\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("unknown explicit fixture state %q", state)
	}
	r.Git("init", "-q")
	t.Cleanup(func() {
		cleanup := time.Now()
		// Cancel through the gate's process-identity checks while the broker is
		// still available. Rescan because a queue entry can be becoming a runner.
		cancelled := map[string]bool{}
		settled := false
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
			active := map[string]bool{}
			for _, pattern := range []string{"queue/*.json", "state/running/*.json", "state/testing/*.json"} {
				files, _ := filepath.Glob(filepath.Join(r.Home, filepath.FromSlash(pattern)))
				for _, f := range files {
					active[strings.TrimSuffix(filepath.Base(f), ".json")] = true
				}
			}
			if len(active) == 0 {
				settled = true
				break
			}
			for id := range active {
				if !cancelled[id] {
					code, out, errout := r.Exec("cancel", id)
					cancelled[id] = true
					if code > 1 {
						t.Errorf("owned job cancellation failed: %s exit=%d %s%s", id, code, out, errout)
					}
				}
			}
		}
		r.StopServices()
		if !settled {
			t.Errorf("owned job records did not quiesce; retained fixture %s", r.Root)
		}
		r.phase("cleanup", cleanup)
		if t.Failed() {
			t.Logf("retained failing fixture: %s", r.Root)
			return
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := os.RemoveAll(r.Root)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("owned fixture did not settle: %v", err)
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
	r.phase("fixture", start)
	return r
}

func (r *Rig) phase(name string, start time.Time) {
	r.T.Helper()
	r.T.Logf("RR_PHASE %s %.6f", name, time.Since(start).Seconds())
}

// Case gives an intentional state transition its own assertion name. Run the
// complete journey, because later phases depend on the earlier transitions.
// Callers return when a prerequisite phase fails; independent cases use a new rig.
func (r *Rig) Case(name string, body func(*testing.T)) bool {
	parent := r.T
	return parent.Run(name, func(t *testing.T) {
		r.T = t
		defer func() { r.T = parent }()
		body(t)
	})
}
func (r *Rig) envList() []string {
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+r.Env[k])
	}
	return out
}
func (r *Rig) Write(rel, content string) {
	r.T.Helper()
	p := filepath.Join(r.Repo, filepath.FromSlash(rel))
	if filepath.IsAbs(rel) {
		p = rel
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		r.T.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		r.T.Fatal(err)
	}
}
func (r *Rig) Read(path string) string {
	r.T.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.Repo, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		r.T.Fatal(err)
	}
	return string(raw)
}
func (r *Rig) Config(cfg M) {
	r.T.Helper()
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		r.T.Fatal(err)
	}
	r.Write("gate.json", string(raw)+"\n")
}
func (r *Rig) Git(args ...string) string {
	r.T.Helper()
	c := exec.Command("git", args...)
	c.Dir = r.Repo
	c.Env = r.envList()
	raw, err := c.CombinedOutput()
	if err != nil {
		r.T.Fatalf("git %v: %v\n%s", args, err, raw)
	}
	return strings.TrimSpace(string(raw))
}
func (r *Rig) Commit(message string) string {
	r.T.Helper()
	r.Git("add", "-A")
	r.Git("commit", "-q", "-m", message)
	return r.Git("rev-parse", "HEAD")
}
func (r *Rig) Exec(args ...string) (int, string, string) {
	r.T.Helper()
	start := time.Now()
	c := exec.Command(r.Bin, args...)
	c.Dir = r.Repo
	c.Env = r.envList()
	var out, errout bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errout
	err := c.Run()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			r.T.Fatalf("start gate %v: %v", args, err)
		}
	}
	r.phase("gate."+strings.Join(args[:minInt(1, len(args))], ""), start)
	return code, out.String(), errout.String()
}

func (r *Rig) Paths() map[string]string {
	r.T.Helper()
	code, out, stderr := r.Exec("paths", "--json")
	var paths map[string]string
	err := json.Unmarshal([]byte(out), &paths)
	Assert(r.T, code == 0 && err == nil, "engine paths: %d %v\n%s%s", code, err, out, stderr)
	for _, key := range []string{"home", "build_dir", "cache_dir", "artifacts_dir", "builds_dir", "local_identities_file", "unit_use_dir", "compile_lane_lock"} {
		Assert(r.T, filepath.IsAbs(paths[key]), "engine omitted an absolute %s: %v", key, paths)
	}
	Assert(r.T, filepath.Clean(paths["home"]) == filepath.Clean(r.Home), "paths answered for another gate home: %v", paths)
	return paths
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func (r *Rig) jsonCall(args ...string) (int, M) {
	r.T.Helper()
	code, out, stderr := r.Exec(args...)
	return r.decodeReply(code, out, stderr, args)
}

func (r *Rig) decodeReply(code int, out, stderr string, args []string) (int, M) {
	r.T.Helper()
	var reply M
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		r.T.Fatalf("gate %v code=%d: JSON %v\n%s\n%s", args, code, err, out, stderr)
	}
	if reply == nil || Text(reply, "status") == "" {
		r.T.Fatalf("gate %v omitted its status: %s", args, out)
	}
	// A missing/malformed jobs list must never masquerade as a zero-work hit.
	if len(args) > 0 && (args[0] == "ci" || args[0] == "run") {
		if _, ok := reply["jobs"].([]any); !ok {
			r.T.Fatalf("gate %v omitted a valid jobs array: %s", args, out)
		}
	}
	for _, field := range []string{"jobs", "results", "job_results", "go_qa"} {
		if v, exists := reply[field]; exists && v != nil {
			rows, ok := v.([]any)
			Assert(r.T, ok, "invalid %s array in gate reply: %v", field, reply)
			for _, row := range rows {
				_, ok := row.(map[string]any)
				Assert(r.T, ok, "invalid %s row in gate reply: %v", field, reply)
			}
		}
	}
	return code, reply
}
func (r *Rig) CI(to string, args ...string) (int, M) {
	if r.Door != nil {
		return r.packagedRequest(to, args...)
	}
	return r.jsonCall(append([]string{"ci", r.Repo, "--to", to, "--json"}, args...)...)
}
func (r *Rig) Run(to string, args ...string) (int, M) {
	if r.Door != nil {
		return r.packagedRequest(to, args...)
	}
	return r.jsonCall(append([]string{"run", r.Repo, "--to", to, "--json"}, args...)...)
}
func (r *Rig) Wait(reply M) []M {
	r.T.Helper()
	var ids []string
	for _, job := range Rows(reply["jobs"]) {
		ids = append(ids, Text(job, "job"))
	}
	return r.waitJobs(ids...)
}

func (r *Rig) waitJobs(ids ...string) []M {
	r.T.Helper()
	if len(ids) == 0 {
		return nil
	}
	args := []string{"wait"}
	seen := map[string]bool{}
	for _, id := range ids {
		Assert(r.T, id != "" && !seen[id], "missing or duplicate job in %v", ids)
		seen[id] = true
		args = append(args, id)
	}
	args = append(args, "--timeout", "30")
	code, out, stderr := r.Exec(args...)
	Assert(r.T, code == 0 || code == 1, "gate wait %v: exit=%d\n%s%s", ids, code, out, stderr)
	want := 0
	var results []M
	for _, id := range ids {
		path := filepath.Join(r.Home, "jobs", id, "result.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			r.T.Fatalf("terminal result missing for %s: %v\n%s\n%s", id, err, out, stderr)
		}
		var row M
		if err := json.Unmarshal(raw, &row); err != nil {
			r.T.Fatal(err)
		}
		Assert(r.T, Text(row, "job") == id && Text(row, "status") != "", "invalid result for %s: %v", id, row)
		if Text(row, "status") != "pass" {
			want = 1
		}
		results = append(results, row)
	}
	Assert(r.T, code == want, "gate wait %v: exit=%d, want %d from terminal results %v\n%s%s", ids, code, want, results, out, stderr)
	return results
}
func (r *Rig) StartServices() { r.T.Helper(); r.StartOnly("serve", "broker") }

// StartOnly starts the named services: "serve" alone takes and queues requests
// with dispatch paused, so a test can change an owned record before "broker" runs it.
func (r *Rig) StartOnly(names ...string) {
	r.T.Helper()
	start := time.Now()
	broker := false
	for _, name := range names {
		broker = broker || name == "broker"
		c := exec.Command(r.Bin, name)
		c.Dir = r.Repo
		c.Env = r.envList()
		log, err := os.Create(filepath.Join(r.Root, name+".log"))
		if err != nil {
			r.T.Fatal(err)
		}
		c.Stdout, c.Stderr = log, log
		if err := c.Start(); err != nil {
			r.T.Fatal(err)
		}
		record, _ := json.Marshal(M{"pid": c.Process.Pid, "program": r.Bin, "service": name, "started_at": time.Now().UTC().Format(time.RFC3339Nano)})
		if f, err := os.OpenFile(filepath.Join(r.Root, "owned-processes.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
			_, _ = f.Write(append(record, '\n'))
			_ = f.Close()
		}
		r.procs = append(r.procs, c)
		r.logs = append(r.logs, log)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		code, out, _ := r.Exec("status", "--json")
		var status M
		if code == 0 && json.Unmarshal([]byte(out), &status) == nil && status["gate"] == true && (!broker || status["broker"] == true) {
			r.phase("readiness", start)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.T.Fatalf("owned gate services did not become ready; %s", r.Root)
}
func (r *Rig) StopServices() {
	for _, p := range r.procs {
		if p.Process != nil {
			_ = p.Process.Kill()
			_ = p.Wait()
		}
	}
	for _, f := range r.logs {
		_ = f.Close()
	}
	r.procs = nil
	r.logs = nil
}
func (r *Rig) Events(label string) []M {
	r.T.Helper()
	raw, err := os.ReadFile(r.Ledger)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.T.Fatal(err)
	}
	var out []M
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var e M
		if err := json.Unmarshal(line, &e); err != nil {
			r.T.Fatalf("invalid independent ledger: %s", line)
		}
		if label == "" || Text(e, "label") == label {
			out = append(out, e)
		}
	}
	return out
}
func (r *Rig) Count(label string) int {
	n := 0
	for _, e := range r.Events(label) {
		if Text(e, "kind") == "start" {
			n++
		}
	}
	return n
}
func (r *Rig) Probe(args ...string) string {
	parts := []string{fmt.Sprintf("%q", ProbePath())}
	for _, a := range args {
		parts = append(parts, fmt.Sprintf("%q", a))
	}
	return strings.Join(parts, " ")
}
func (r *Rig) Step(label, input, output string) string {
	return r.Probe("step", r.Ledger, label, input, output)
}
func (r *Rig) Check(label, input string) M {
	return M{"id": label, "cmd": r.Probe("check", r.Ledger, label, input), "reads": []string{input}}
}
func (r *Rig) FloorChecks() []any { return []any{M{"id": "standard", "standard": true}} }

// Await binds a readiness marker to its admitted job. Dispatch may be slow
// under load. A terminal result always wins over a stale marker.
func (r *Rig) Await(path, job string) {
	r.T.Helper()
	dir := filepath.Join(r.Home, "jobs", job)
	// A queued job has no record under jobs/ until the broker claims it; wait for that, bounded like the hold.
	raw, err := os.ReadFile(filepath.Join(dir, "job.json"))
	for claim := time.Now().Add(2 * time.Minute); os.IsNotExist(err) && time.Now().Before(claim); raw, err = os.ReadFile(filepath.Join(dir, "job.json")) {
		time.Sleep(25 * time.Millisecond)
	}
	var spec struct {
		ID       string
		Deadline float64
	}
	if err != nil || json.Unmarshal(raw, &spec) != nil || spec.ID != job || spec.Deadline <= 0 {
		r.T.Fatalf("invalid admission record for %s: %v %s", job, err, raw)
	}
	// Bound setup by the same two minutes as the probe's own hold.
	end := time.Now().Add(2 * time.Minute)
	if limit := time.Unix(0, int64(spec.Deadline*1e9)); limit.Before(end) {
		end = limit
	}
	for time.Now().Before(end) {
		if result, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
			r.T.Fatalf("job %s ended before readiness %s: %s", job, path, result)
		} else if !os.IsNotExist(err) {
			r.T.Fatal(err)
		}
		if info, err := os.Stat(path); err == nil {
			if info.Size() > 0 {
				return
			}
		} else if !os.IsNotExist(err) {
			r.T.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	r.T.Fatalf("job %s did not produce %s before %s", job, path, end)
}
func Rows(v any) []M {
	if direct, ok := v.([]M); ok {
		return direct
	}
	if v == nil {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		panic(fmt.Sprintf("test expected an object array, got %T: %v", v, v))
	}
	var out []M
	for _, row := range items {
		m, ok := row.(map[string]any)
		if !ok {
			panic(fmt.Sprintf("test expected an object row, got %T: %v", row, row))
		}
		out = append(out, m)
	}
	return out
}
func Text(m M, key string) string { s, _ := m[key].(string); return s }
func Assert(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func AssertPass(t *testing.T, code int, reply M) {
	t.Helper()
	status := Text(reply, "status")
	final := Text(reply, "final")
	if code != 0 || (final != "" && final != "pass") || (final == "" && status != "pass") || status == "fail" || status == "timeout" || status == "refused" {
		t.Fatalf("expected real gate pass: code=%d reply=%v", code, reply)
	}
	for _, field := range []string{"results", "job_results", "go_qa"} {
		for _, row := range Rows(reply[field]) {
			if s := Text(row, "status"); s != "" && s != "pass" {
				t.Fatalf("successful aggregate hid a non-pass %s row: %v", field, row)
			}
		}
	}
}
func AwaitProcessExit(t *testing.T, pid int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !ProcessAlive(pid) {
			return
		}
	}
	t.Fatalf("owned descendant %d still alive after cancellation", pid)
}
