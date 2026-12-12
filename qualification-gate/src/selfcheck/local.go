package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// e2eLocal runs the end-to-end tests on this machine in three groups at once (the owner, 12 December 2026: "if
// github did 3 machines, we should be running 3 in parallel"), in shape (a') (Gate boss, 12 December): the heavy
// lane (e2eHeavy, whole-machine compiles) one test at a time, and every other test dealt by weight into two groups
// of at most two tests at a time each. Each group's fixtures are in a folder of its own.
// The test programs are built once and shared; the parts are checked to hold every test exactly once; each part's
// tests are logged as JSON; the run is timed against CI's measured times, sampled for CPU, memory and disk every
// five seconds, and stopped, process trees and all, at its limit.
func e2eLocal(src string, args []string) int {
	n, limit, out := 3, 20*time.Minute, filepath.Join(os.TempDir(), "gate-e2e-local")
	alerts := []struct {
		at   time.Duration
		what string
	}{{251 * time.Second, "CI's slowest Windows e2e step"}, {328 * time.Second, "CI's slowest tests job"}, {654 * time.Second, "CI's whole run"}}
	for i := 0; i+1 < len(args); i += 2 {
		switch args[i] {
		case "--limit":
			if d, err := time.ParseDuration(args[i+1]); err == nil {
				limit = d
			}
		case "--out":
			out = args[i+1]
		}
	}
	_ = os.MkdirAll(out, 0o755)
	summary, _ := os.Create(filepath.Join(out, "summary.txt"))
	defer summary.Close()
	say := func(format string, a ...any) {
		line := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, a...)
		fmt.Println(line)
		fmt.Fprintln(summary, line)
	}
	begun := time.Now()

	// 1. The programs, once: the gate, its other version, the test step, and the test binary itself.
	ext := map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"]
	bins := filepath.Join(out, "bins")
	_ = os.RemoveAll(bins)
	_ = os.MkdirAll(bins, 0o755)
	for _, b := range [][]string{
		{"build", "-trimpath", "-o", filepath.Join(bins, "gate"+ext), "."},
		{"build", "-trimpath", "-ldflags", "-X main.version=9.9.9", "-o", filepath.Join(bins, "gate-alt"+ext), "."},
		{"build", "-trimpath", "-o", filepath.Join(bins, "teststep"+ext), filepath.Join("e2e", "testdata", "teststep", "main.go")},
		{"test", "-c", "-o", filepath.Join(bins, "e2e.test"+ext), "./e2e"},
	} {
		c := exec.Command("go", b...)
		c.Dir, c.Env = src, append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := c.CombinedOutput(); err != nil {
			say("FAIL: go %s: %v\n%s", strings.Join(b, " "), err, raw)
			return 1
		}
	}
	say("built the test programs once in %s", time.Since(begun).Round(time.Second))

	// 2. The heavy lane and two groups, and every test in exactly one.
	heavy := map[string]bool{}
	for _, name := range e2eHeavy {
		heavy[name] = true
	}
	rest, err := e2eDeal(src, n-1, heavy)
	if err != nil {
		say("FAIL: %v", err)
		return 1
	}
	parts := append([][]string{e2eHeavy}, rest...)
	parallel := []int{1, 2, 2} // tests at a time: the heavy lane alone, the groups two each
	list := exec.Command(filepath.Join(bins, "e2e.test"+ext), "-test.list", ".")
	list.Dir, list.Env = filepath.Join(src, "e2e"), append(os.Environ(), "GATE_E2E_BINS="+bins)
	raw, err := list.Output()
	if err != nil {
		say("FAIL: listing the tests: %v", err)
		return 1
	}
	seen := map[string]int{}
	for k, part := range parts {
		for _, name := range part {
			if _, twice := seen[name]; twice {
				say("FAIL: %s is in two parts", name)
				return 1
			}
			seen[name] = k + 1
		}
	}
	all, listed := strings.Fields(string(raw)), map[string]bool{}
	for _, name := range all {
		listed[name] = true
		if strings.HasPrefix(name, "Test") && seen[name] == 0 {
			say("FAIL: %s is in no part", name)
			return 1
		}
	}
	// What this system's binary holds: a test built only elsewhere (a Unix-only file) is in a part's pattern but
	// is not expected to answer here (Gate boss, 12 December).
	expect := make([]map[string]bool, n)
	for k, part := range parts {
		expect[k] = map[string]bool{}
		for _, name := range part {
			if listed[name] {
				expect[k][name] = true
			}
		}
	}
	say("%d tests: %d in the heavy lane (one at a time), %d and %d in two groups (two at a time); each in exactly one",
		len(all), len(parts[0]), len(parts[1]), len(parts[2]))

	// The parts' temporary folders (each test's fixture lives there) are this run's own, removed exactly when it
	// ends, however it ends; earlier runs' folders are not touched.
	scratch := filepath.Join(out, "tmp")
	_ = os.RemoveAll(scratch)
	_ = os.MkdirAll(scratch, 0o755)
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			say("note: this run's temporary folder %s could not be removed: %v", scratch, err)
		}
	}()
	// 3. The groups at once. Each has a temporary folder of its own, so no two groups' fixtures share a path.
	var mu sync.Mutex
	running := map[string]time.Time{} // test -> when it last started or went on (not while paused for a place)
	most := 0                         // the most tests running at once, all groups together, as measured
	type result struct {
		pass, fail, skip int
		failed           []string
		durations        map[string]float64
		wall             time.Duration
		exit             error
	}
	results := make([]result, n)
	var cmds []*exec.Cmd
	var wg sync.WaitGroup
	for k := range parts {
		k := k
		c := exec.Command("go", "tool", "test2json", "-t", "-p", "e2e", filepath.Join(bins, "e2e.test"+ext),
			"-test.v=test2json", "-test.count=1", "-test.timeout", (limit - time.Minute).String(),
			"-test.parallel", fmt.Sprint(parallel[k]), "-test.run", "^("+strings.Join(parts[k], "|")+")$")
		own := filepath.Join(scratch, fmt.Sprintf("group-%d", k+1))
		_ = os.MkdirAll(own, 0o755)
		c.Dir = filepath.Join(src, "e2e")
		c.Env = append(os.Environ(), "GATE_E2E_BINS="+bins, "TEMP="+own, "TMP="+own, "TMPDIR="+own, "GOTMPDIR="+own)
		pipe, _ := c.StdoutPipe()
		c.Stderr = c.Stdout
		log, _ := os.Create(filepath.Join(out, fmt.Sprintf("part-%d.jsonl", k+1)))
		if err := c.Start(); err != nil {
			say("FAIL: group %d did not start: %v", k+1, err)
			return 1
		}
		cmds = append(cmds, c)
		results[k].durations = map[string]float64{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer log.Close()
			scan := bufio.NewScanner(io.TeeReader(pipe, log))
			scan.Buffer(make([]byte, 1<<20), 64<<20)
			for scan.Scan() {
				var ev struct {
					Action, Test string
				}
				if json.Unmarshal(scan.Bytes(), &ev) != nil || ev.Test == "" || strings.Contains(ev.Test, "/") {
					continue
				}
				mu.Lock()
				switch ev.Action {
				case "run", "cont":
					running[ev.Test] = time.Now()
					most = max(most, len(running))
				case "pause": // waiting for a place: its time from here is not its own
					results[k].durations[ev.Test] += time.Since(running[ev.Test]).Seconds()
					delete(running, ev.Test)
				case "pass", "fail", "skip":
					if at, ok := running[ev.Test]; ok {
						results[k].durations[ev.Test] += time.Since(at).Seconds()
					}
					delete(running, ev.Test)
					switch ev.Action {
					case "pass":
						results[k].pass++
					case "fail":
						results[k].fail++
						results[k].failed = append(results[k].failed, ev.Test)
					default:
						results[k].skip++
					}
				}
				mu.Unlock()
			}
			results[k].exit = c.Wait()
			results[k].wall = time.Since(begun)
		}()
	}

	// 4. Watch: alerts at CI's times, a sample every five seconds, the hard stop at the limit.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	samples, _ := os.Create(filepath.Join(out, "samples.txt"))
	defer samples.Close()
	next, peakCPU, leastFree, stopped := 0, 0.0, -1.0, false
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	prev := takeSample()
watch:
	for {
		select {
		case <-done:
			break watch
		case <-tick.C:
			now := takeSample()
			line := describe(prev, now)
			peakCPU = max(peakCPU, now.cpuBusy(prev))
			prev = now
			if leastFree < 0 || now.freeMB < leastFree {
				leastFree = now.freeMB
			}
			fmt.Fprintf(samples, "%s %6.0fs %s\n", time.Now().Format("15:04:05"), time.Since(begun).Seconds(), line)
			elapsed := time.Since(begun)
			for next < len(alerts) && elapsed >= alerts[next].at {
				mu.Lock()
				var still []string
				for name, at := range running {
					still = append(still, fmt.Sprintf("%s (%s)", name, time.Since(at).Round(time.Second)))
				}
				mu.Unlock()
				sort.Strings(still)
				say("ALERT: %s crossed %s (%s); still running: %s; %s", elapsed.Round(time.Second), alerts[next].what, alerts[next].at, strings.Join(still, ", "), line)
				next++
			}
			if elapsed >= limit {
				say("STOP: the %s limit was reached; ending every part and what it started", limit)
				for _, c := range cmds {
					if c.Process != nil {
						killTree(c.Process.Pid)
					}
				}
				stopped = true
				select {
				case <-done:
				case <-time.After(time.Minute):
					say("FAIL: a part did not end within a minute of being stopped")
				}
				break watch
			}
		}
	}

	// 5. The answer: nothing hidden. Any failing test, any part that did not end cleanly, or the stop, is a FAIL.
	failed := stopped
	var slowest []string
	all2 := map[string]float64{}
	for k, r := range results {
		busy := 0.0
		for _, d := range r.durations {
			busy += d
		}
		say("group %d/%d (%d at a time): %d passed, %d failed, %d skipped, wall %s, its tests' own time %.0fs, exit %v",
			k+1, n, parallel[k], r.pass, r.fail, r.skip, r.wall.Round(time.Second), busy, r.exit)
		var missing []string
		for name := range expect[k] {
			if _, answered := r.durations[name]; !answered {
				missing = append(missing, name)
			}
		}
		if r.fail > 0 || r.exit != nil || len(missing) > 0 || len(r.durations) != len(expect[k]) {
			failed = true
			sort.Strings(missing)
			say("  group %d answered for %d of its %d tests here; unanswered: %s", k+1, len(r.durations), len(expect[k]), strings.Join(missing, ", "))
		}
		for _, name := range r.failed {
			say("  FAIL %s", name)
		}
		for name, d := range r.durations {
			all2[name] = d
		}
	}
	for name := range all2 {
		slowest = append(slowest, name)
	}
	sort.Slice(slowest, func(a, b int) bool { return all2[slowest[a]] > all2[slowest[b]] })
	for i := 0; i < min(15, len(slowest)); i++ {
		say("  slow %6.1fs %s", all2[slowest[i]], slowest[i])
	}
	wall := time.Since(begun)
	say("wall %s: %+.0fs against CI's slowest Windows e2e step (251s), %+.0fs against its whole run (654s); at most %d tests ran at once; peak CPU %.0f%%, least free memory %.0f MB; samples in %s",
		wall.Round(time.Second), wall.Seconds()-251, wall.Seconds()-654, most, peakCPU, leastFree, filepath.Join(out, "samples.txt"))
	if failed {
		say("FAIL")
		return 1
	}
	say("pass")
	return 0
}
