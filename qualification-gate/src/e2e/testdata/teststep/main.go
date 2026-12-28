//go:build ignore

// Cross-platform black-box test step & mock tool binary for Go E2E acceptance tests.
// Eliminates Python/shell quoting differences across Windows, macOS, and Linux.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

func appendEvent(ledger string, ev map[string]any) {
	if ledger == "" {
		return
	}
	b, _ := json.Marshal(ev)
	b = append(b, '\n')
	for i := 0; i < 40; i++ {
		f, err := os.OpenFile(ledger, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.Write(b)
			_ = f.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ask(gate, op, out string) {
	c := exec.Command(gate, "authorize", "--operation", op)
	raw, _ := c.Output()
	var answer any
	_ = json.Unmarshal(raw, &answer)
	appendEvent(out, map[string]any{"op": op, "code": c.ProcessState.ExitCode(), "answer": answer})
}

// liveBlueprint answers as a Blueprint provider that looks at the folder it is pointed at: the commit there and
// its files. The mode file beside the program makes one answer wrong in one way.
func liveBlueprint(mode, selfDir, sub, root string) {
	if f, err := os.OpenFile(filepath.Join(selfDir, "membrane.calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(sub + " " + root + "\n")
		_ = f.Close()
	}
	git := func(args ...string) string {
		out, _ := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
		return strings.TrimSpace(string(out))
	}
	sha := git("rev-parse", "HEAD")
	var paths, files []string
	for _, p := range strings.Split(git("ls-files"), "\n") {
		if p != "" {
			paths = append(paths, p)
			if strings.HasSuffix(p, ".ts") {
				files = append(files, p)
			}
		}
	}
	gen := "xxh128:fixture"
	pick := func(yes bool, a, b string) string {
		if yes {
			return a
		}
		return b
	}
	var answer map[string]any
	if sub == "status" {
		answer = map[string]any{"schema": "membrane.blueprint.v1", "operation": "status", "state": "fresh", "fresh": true,
			"complete": true, "generationId": gen, "sourceHash": "xxh128:fixturehash", "repoRoot": root,
			"sourceObservation":     map[string]any{"head": pick(mode == "wrong", "bad", sha), "dirty": false},
			"truncationReasonCount": 0, "truncationReasonsOmitted": 0,
			"freshnessReceipt": map[string]any{"schema": "BlueprintFreshnessReceiptV1",
				"freshness": pick(mode == "stale", "stale", "fresh"), "generationId": gen,
				"observationMode": "live_observation", "liveSourceObserved": mode != "unobserved",
				"current":    map[string]any{"available": true, "dirty": false, "vcs_revision": sha},
				"generation": map[string]any{"indexed_revision": sha}}}
	} else {
		findings, omissions, hashes := []any{}, []any{}, map[string]string{}
		if mode == "finding" {
			findings = append(findings, map[string]any{"message": "fixture unresolved reference"})
		}
		for _, p := range paths {
			hashes[p] = "xxh128:fixture"
			if !strings.HasSuffix(p, ".ts") {
				omissions = append(omissions, map[string]any{"path": p, "reason": "unsupported_language"})
			}
		}
		if mode == "omission" {
			omissions = append(omissions, map[string]any{"path": files[0], "reason": "unsupported_language"})
		}
		answer = map[string]any{"schema": "membrane.blueprint.v1", "kind": "findings.get", "freshness": "current",
			"generationId": pick(mode == "different", "different", gen), "root": root,
			"coverage": map[string]any{"filesParsed": len(files), "filesScanned": len(paths), "omissionCount": len(omissions)},
			"findings": findings, "omissions": omissions, "perFileContentHashes": hashes}
		if mode == "missing" {
			delete(answer, "findings")
		}
		if mode == "partial" {
			delete(hashes, files[0])
		}
		if mode == "garbage" {
			fmt.Println("not json")
			return
		}
	}
	raw, _ := json.Marshal(answer)
	fmt.Println(string(raw))
}

func nowSec() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// recordCargo notes the call and hands it to the real Cargo, whose path lies beside this program. Where edits.txt names a crate and a file, the
// build of that crate runs with the file edited, and the build of any other puts it back.
func recordCargo(dir string) {
	args, calls := strings.Join(os.Args[1:], " "), filepath.Join(filepath.Dir(dir), "cargo-calls.log")
	note := func(file, line string) {
		out, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = out.WriteString(line + "\n")
			_ = out.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "the call of Cargo could not be recorded:", err)
			os.Exit(97)
		}
	}
	note(calls, os.Getenv("CARGO_TARGET_DIR")+"|"+os.Getenv("CARGO_BUILD_BUILD_DIR")+"|"+args)
	note(calls+".host", os.Getenv("CARGO_BUILD_TARGET")+" "+strings.SplitN(args, " ", 2)[0])
	if edits, err := os.ReadFile(filepath.Join(dir, "edits.txt")); err == nil && strings.HasPrefix(args, "build ") {
		crate, file, _ := strings.Cut(string(edits), "\n")
		text := "as it was\n"
		if strings.HasPrefix(args, "build -p "+crate+" ") {
			text = "edited\n"
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(97)
		}
	}
	real, _ := os.ReadFile(filepath.Join(dir, "real.txt"))
	cmd := exec.Command(string(real), os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); cmd.ProcessState == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(127)
	}
	os.Exit(cmd.ProcessState.ExitCode())
}

func main() {
	// Mock `gh` / `membrane` modes when invoked under those executable names.
	selfPath, _ := os.Executable()
	selfDir := filepath.Dir(selfPath)
	exe := strings.ToLower(strings.TrimSuffix(filepath.Base(selfPath), ".exe"))
	if exe == "cargo" {
		recordCargo(selfDir)
	}
	if exe == "membrane" {
		// Blueprint provider protocol: responds to `membrane blueprint status` and `membrane blueprint findings get`.
		sub := "status"
		if len(os.Args) > 2 {
			sub = os.Args[2]
		}
		var root string
		for i := 0; i+1 < len(os.Args); i++ {
			if os.Args[i] == "--repo-root" {
				root = os.Args[i+1]
			}
		}
		if mode, err := os.ReadFile(filepath.Join(selfDir, "membrane.mode")); err == nil {
			liveBlueprint(strings.TrimSpace(string(mode)), selfDir, sub, root)
			return
		}
		respFile := filepath.Join(selfDir, "bp-"+sub+".json")
		raw, _ := os.ReadFile(respFile)
		text := strings.ReplaceAll(string(raw), "__ROOT__", strings.ReplaceAll(root, `\`, `\\`))
		fmt.Print(text)
		return
	}
	if exe == "cmake" || exe == "clang" || exe == "swift" {
		// A native build tool, as cmake or xcodebuild would be: it notes when it ran, works a while, and may
		// start another native tool by name, as cmake starts a compiler.
		if len(os.Args) == 2 && os.Args[1] == "--version" {
			fmt.Println("fake tool 1.0")
			return
		}
		note := func(kind string) { // a file for each line: two tools that start together cannot write over each other
			line := fmt.Sprintf("%s %f %s %d\n", kind, nowSec(), exe, os.Getpid())
			_ = os.WriteFile(filepath.Join(os.Getenv("TOOLLOG"), fmt.Sprintf("%s-%d", kind, os.Getpid())), []byte(line), 0o644)
		}
		note("start")
		time.Sleep(1500 * time.Millisecond)
		for _, a := range os.Args[1:] {
			if a == "nested" {
				c := exec.Command("clang", "-c", "x.c")
				c.Stdout, c.Stderr = os.Stdout, os.Stderr
				if err := c.Run(); err != nil {
					os.Exit(1)
				}
			}
		}
		note("end")
		return
	}
	if exe == "wrap" {
		// A compiler wrapper that notes when each compile of a crate named k... starts and ends, and makes it
		// take a second. Each note is one write, so two compilers never mix a line.
		args := os.Args[1:]
		timed := false
		for i := 0; i+1 < len(args); i++ {
			timed = timed || (args[i] == "--crate-name" && strings.HasPrefix(args[i+1], "k"))
		}
		stamp := func(kind string) {
			if f, err := os.OpenFile(os.Getenv("WRAPLOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				_, _ = f.WriteString(fmt.Sprintf("%s %.9f\n", kind, nowSec()))
				_ = f.Close()
			}
		}
		if timed {
			stamp("start")
			time.Sleep(time.Second)
		}
		c := exec.Command(args[0], args[1:]...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		err := c.Run()
		if timed {
			stamp("end")
		}
		if err != nil {
			if c.ProcessState != nil {
				os.Exit(c.ProcessState.ExitCode())
			}
			os.Exit(1)
		}
		return
	}
	if exe == "rustc" {
		// A compiler that says of itself what the file beside it says: a test changes the toolchain by changing
		// the file.
		said, _ := os.ReadFile(filepath.Join(selfDir, "rustc-says.txt"))
		fmt.Print(string(said))
		return
	}
	if exe == "gh" {
		logFile := os.Getenv("MOCK_GH_LOG")
		if logFile == "" {
			// Fallback: sibling file beside mock gh binary (stepEnv scrubs undeclared vars).
			logFile = filepath.Join(selfDir, "gh-calls.log")
		}
		line := strings.Join(os.Args[1:], " ") + "\n"
		if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
		if _, err := os.Stat(filepath.Join(selfDir, "gh-fail")); err == nil {
			fmt.Fprintln(os.Stderr, "mock gh forced failure")
			os.Exit(1)
		}
		if len(os.Args) >= 3 && os.Args[1] == "api" {
			endpoint := ""
			for _, a := range os.Args[2:] {
				if strings.HasPrefix(a, "repos/") {
					endpoint = a
					break
				}
			}
			_, noDefaultWorkflow := os.Stat(filepath.Join(selfDir, "gh-no-default-workflow"))
			switch {
			case strings.Contains(endpoint, "/git/ref/heads/"):
				branch := strings.SplitN(endpoint, "/git/ref/heads/", 2)
				head, err := os.ReadFile(filepath.Join(selfDir, "gh-"+branch[1]+"-head"))
				if err == nil {
					if strings.TrimSpace(string(head)) == "missing" {
						fmt.Fprintln(os.Stderr, "gh: HTTP 404")
						os.Exit(1)
					}
					fmt.Println(strings.TrimSpace(string(head)))
					return
				}
				if _, err := os.Stat(filepath.Join(selfDir, "gh-unpushed")); err == nil {
					fmt.Fprintln(os.Stderr, "gh: HTTP 404")
					os.Exit(1)
				}
				// By default this fixture's fake upstream follows its own local refs.
				for _, ref := range []string{"refs/remotes/origin/" + branch[1], "HEAD"} {
					if sha, err := exec.Command("git", "rev-parse", "--verify", ref).Output(); err == nil {
						fmt.Print(string(sha))
						return
					}
				}
				fmt.Fprintln(os.Stderr, "mock gh: upstream branch was not configured")
				os.Exit(1)
			// With no ref query the Contents API reads the public repository's default branch.
			case strings.Contains(endpoint, "/contents/.github/workflows/"), strings.HasSuffix(endpoint, "/dispatches") && noDefaultWorkflow == nil:
				if noDefaultWorkflow == nil {
					fmt.Fprintln(os.Stderr, "gh: workflow is not on the default branch (HTTP 404)")
					os.Exit(1)
				}
				fmt.Println("file")
				return
			case strings.HasSuffix(endpoint, "/dispatches"): // REST dispatch, API 2026-03-10: names the run it started
				if _, err := os.Stat(filepath.Join(selfDir, "gh-dispatch-fails")); err == nil {
					fmt.Fprintln(os.Stderr, "gh: HTTP 502 (the run may or may not have started)")
					os.Exit(1)
				}
				if _, err := os.Stat(filepath.Join(selfDir, "gh-no-run-id")); err == nil {
					fmt.Println("{}")
				} else if _, err := os.Stat(filepath.Join(selfDir, "gh-by-commit")); err == nil { // each commit has a run of its own, numbered after it
					_, sha, _ := strings.Cut(line, "inputs[expected_sha]=")
					id, _ := strconv.ParseInt(sha[:8], 16, 64)
					fmt.Printf("{\"workflow_run_id\": %d}\n", 1+id)
				} else {
					fmt.Println(`{"workflow_run_id": 27100000001, "run_url": "https://api.github.com/x", "html_url": "https://github.com/x"}`)
				}
				return
			case strings.Contains(endpoint, "/actions/runs/") && strings.HasSuffix(endpoint, "/cancel"): // G16: the log records it
				fmt.Println("{}")
				return
			case strings.Contains(endpoint, "/actions/runs/"): // a run as the test sets it: "<status> <head_sha> [conclusion]"
				if next, _ := filepath.Glob(filepath.Join(selfDir, "gh-says-*")); len(next) > 0 { // whole answers with their headers, one for each read, and gh ends as it does on an error
					said, _ := os.ReadFile(next[0])
					_ = os.Remove(next[0])
					fmt.Print(string(said))
					fmt.Fprintln(os.Stderr, "gh: refused")
					os.Exit(1)
				}
				if slices.Contains(os.Args, "-i") {
					fmt.Print("HTTP/2.0 200 OK\r\nX-Ratelimit-Remaining: 4000\r\n\r\n")
				}
				said, err := os.ReadFile(filepath.Join(selfDir, "gh-run-"+filepath.Base(strings.TrimSuffix(endpoint, "/attempts/1"))))
				if err != nil {
					said, err = os.ReadFile(filepath.Join(selfDir, "gh-run"))
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "gh: HTTP 404")
					os.Exit(1)
				}
				fmt.Print(string(said))
				if diagnostic, err := os.ReadFile(filepath.Join(selfDir, "gh-run-stderr")); err == nil {
					fmt.Fprint(os.Stderr, string(diagnostic))
				}
				return
			case strings.HasSuffix(endpoint, "/git/commits"): // the binding's record commit; --jq .sha
				fmt.Println("c0ffee0000000000000000000000000000000001")
				return
			case strings.HasSuffix(endpoint, "/git/refs"): // create-only: GitHub refuses a ref that exists
				if _, err := os.Stat(filepath.Join(selfDir, "gh-ref-exists")); err == nil {
					fmt.Fprintln(os.Stderr, "gh: Reference already exists (HTTP 422)")
					os.Exit(1)
				}
				fmt.Println(`{"ref": "created"}`)
				return
			}
			if strings.Contains(endpoint, "/commits/") {
				if _, err := os.Stat(filepath.Join(selfDir, "gh-unpushed")); err == nil {
					fmt.Fprintln(os.Stderr, "404 Not Found")
					os.Exit(1)
				}
				fmt.Println(endpoint[strings.LastIndex(endpoint, "/")+1:])
				return
			}
			if _, err := os.Stat(filepath.Join(selfDir, "gh-private")); err == nil {
				fmt.Println("true")
			} else {
				fmt.Println("false")
			}
			return
		}
		fmt.Println("mock gh workflow dispatched")
		return
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: teststep <check|step|edit|env|spawn|child|blueprint|fail|pass> ...")
		os.Exit(2)
	}
	mode := os.Args[1]
	args := os.Args[2:]
	if strings.HasSuffix(mode, ".sealed") {
		// A sealed script, as a signing script run by its interpreter is: the file's one line is the action.
		raw, _ := os.ReadFile(mode)
		mode = strings.TrimSpace(string(raw))
	}
	switch mode {
	case "pass":
		return
	case "hold":
		// hold <file>: waits while the file is there and passes only when it is removed (the test's own release).
		// Any other error reading it fails. A watchdog ends a step whose test was killed outright and never released
		// it: that is a failure, said as one, never a pass (Gate boss, 12 December: a hold that passed by itself
		// after a minute let a job pass and its request answer early).
		// A build step of a repository with Rust holds the machine's one compile line, which the apps wait in: never for long.
		_ = os.WriteFile(args[0]+".pid", []byte(strconv.Itoa(os.Getpid())), 0o644) // who waits, for a test that asks whether it was ended
		limit := 40 * time.Minute
		if list, _ := os.ReadFile(".gate.toml"); os.Getenv("GATE_LANE") == "build" && strings.Contains(string(list), "cargo") {
			limit = 2 * time.Minute
		}
		for end := time.Now().Add(limit); ; time.Sleep(50 * time.Millisecond) {
			_, err := os.Stat(args[0])
			if os.IsNotExist(err) {
				return
			} else if err != nil && !(runtime.GOOS == "windows" && os.IsPermission(err)) { // Windows says so of a file that is being removed
				fmt.Println("hold:", err)
				os.Exit(1)
			} else if time.Now().After(end) {
				fmt.Println("hold: watchdog: " + args[0] + " was not released in " + limit.String() + "; its test is gone or stuck")
				os.Exit(1)
			}
		}
	case "litter":
		// litter: a step that leaves a product, a file in Cargo's deps folder, and a file in Cargo's scratch folder
		target := os.Getenv("GATE_TARGET_DIR")
		for rel, text := range map[string]string{"release/deps/libx-0123456789abcdef.rlib": "x", "tmp/scratch.txt": "s", "bundle.bin": "app"} {
			path := filepath.Join(target, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
		}
		return
	case "setup":
		// setup <ledger> <name> <src>: a setup step that leaves <name>-installed.txt, with what <src> holds
		if len(args) < 3 {
			os.Exit(2)
		}
		appendEvent(args[0], map[string]any{"kind": "setup", "name": args[1], "at": nowSec()})
		text, err := os.ReadFile(args[2])
		if err != nil || os.WriteFile(args[1]+"-installed.txt", text, 0o644) != nil {
			fmt.Println("setup could not install:", err)
			os.Exit(1)
		}
		return
	case "bundle":
		// bundle <ledger> <src> <out>: a careful build tool. It writes <out> only when what <src> holds differs.
		appendEvent(args[0], map[string]any{"kind": "setup", "name": "bundle", "at": nowSec()})
		text, err := os.ReadFile(args[1])
		if old, _ := os.ReadFile(args[2]); err != nil || (string(old) != string(text) && os.WriteFile(args[2], text, 0o644) != nil) {
			fmt.Println("bundle could not write:", err)
			os.Exit(1)
		}
		return
	case "needs":
		// needs <file>: fails unless the file is there
		if len(args) < 1 {
			os.Exit(2)
		}
		if _, err := os.ReadFile(args[0]); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return
	case "sleep":
		// sleep <seconds>: a check or step that takes its time and passes
		if len(args) > 0 {
			if v, err := strconv.ParseFloat(args[0], 64); err == nil {
				time.Sleep(time.Duration(v * float64(time.Second)))
			}
		}
		return
	case "ask":
		// ask <gate> <operation> <answers> [sleep_s]: asks the gate, from inside a step, whether this step may
		// do an operation, and notes the answer
		if len(args) > 3 {
			if v, err := strconv.ParseFloat(args[3], 64); err == nil {
				time.Sleep(time.Duration(v * float64(time.Second)))
			}
		}
		ask(args[0], args[1], args[2])
		return
	case "signer":
		// signer <gate> <operation> <answers>: the sealed signing program. It asks for itself, then starts
		// other code, as a packager starts a bundler, and that asks too.
		ask(args[0], args[1], args[2])
		_ = exec.Command(selfPath, "ask", args[0], args[1], args[2]).Run()
		return
	case "install":
		// install <ledger> <label>: as pnpm does, a node_modules that also holds the time of this install
		_ = os.MkdirAll("node_modules", 0o755)
		_ = os.WriteFile(filepath.Join("node_modules", "package.js"), []byte("one\n"), 0o644)
		_ = os.WriteFile(filepath.Join("node_modules", ".pnpm-workspace-state-v1.json"), []byte(fmt.Sprintf(`{"lastValidatedTimestamp":%d}`, time.Now().UnixNano())), 0o644)
		appendEvent(args[0], map[string]any{"kind": "check", "label": args[1]})
		return
	case "pack-mode":
		dir := os.Getenv("GATE_TARGET_DIR")
		product := filepath.Join(dir, "artifact")
		if args[0] == "change" && os.Chmod(product, 0o755) != nil {
			os.Exit(1)
		}
		info, err := os.Stat(product)
		if err != nil || os.WriteFile(filepath.Join(dir, "archive"), []byte(fmt.Sprint(info.Mode().Perm()&0o111 != 0)), 0o644) != nil {
			os.Exit(1)
		}
		return
	case "made-from":
		// Copy the fixture producer's next bytes without changing its command.
		data, err := os.ReadFile(args[1])
		if err != nil || os.WriteFile(filepath.Join(os.Getenv("GATE_TARGET_DIR"), args[0]), data, 0o644) != nil {
			os.Exit(1)
		}
		return
	case "made":
		// made <name> <text>: writes a file into the step's build folder
		if err := os.WriteFile(filepath.Join(os.Getenv("GATE_TARGET_DIR"), args[0]), []byte(args[1]), 0o644); err != nil {
			os.Exit(1)
		}
		return
	case "unmade":
		// unmade <name>: removes a file from the step's build folder
		if err := os.Remove(filepath.Join(os.Getenv("GATE_TARGET_DIR"), args[0])); err != nil {
			os.Exit(1)
		}
		return
	case "wants":
		// wants <name> <text>: a test that passes only if that file of the build folder says that
		if got, _ := os.ReadFile(filepath.Join(os.Getenv("GATE_TARGET_DIR"), args[0])); string(got) != args[1] {
			fmt.Printf("%s says %q, not %q\n", args[0], got, args[1])
			os.Exit(1)
		}
		return
	case "capture":
		// capture <program> <name>: runs a program of the build folder's release folder and keeps what it
		// printed, as a packager that wraps the binary would
		dir := os.Getenv("GATE_TARGET_DIR")
		program := filepath.Join(dir, "release", args[0])
		if _, err := os.Stat(program + ".exe"); err == nil {
			program += ".exe"
		}
		out, err := exec.Command(program).Output()
		if err != nil || os.WriteFile(filepath.Join(dir, args[1]), out, 0o644) != nil {
			fmt.Println("could not run", program, err)
			os.Exit(1)
		}
		return
	case "print":
		// print <file>: prints what a file holds, as a toolchain asked for its version would
		raw, err := os.ReadFile(args[0])
		if err != nil {
			os.Exit(1)
		}
		fmt.Print(string(raw))
		return
	case "each":
		// each <ledger> <files...>: a per-file check; notes the files it was given and fails if one says BAD
		appendEvent(args[0], map[string]any{"kind": "each", "files": args[1:], "at": nowSec()})
		for _, f := range args[1:] {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), "BAD") {
				os.Exit(1)
			}
		}
		return
	case "cargo-runner-record":
		if len(args) < 2 {
			os.Exit(2)
		}
		appendEvent(args[0], map[string]any{"kind": "cargo-runner", "argv": args[1:]})
		c := exec.Command(args[1], args[2:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			if exited, ok := err.(*exec.ExitError); ok && exited.ExitCode() > 0 {
				os.Exit(exited.ExitCode())
			}
			os.Exit(1)
		}
		return
	case "run":
		// run <program> [args...]: a script that starts a program and ends as it ends
		c := exec.Command(args[0], args[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			os.Exit(1)
		}
		return
	case "gitq":
		// gitq: asks git about the folder the step runs in, as a build script that stamps a version does, and
		// leaves the answers in the build folder
		q := func(args ...string) string {
			out, err := exec.Command("git", args...).Output()
			if err != nil {
				fmt.Println("git", args, err)
				os.Exit(1)
			}
			return strings.TrimSpace(string(out))
		}
		tracked := 0
		for _, line := range strings.Split(q("ls-files"), "\n") {
			if line != "" {
				tracked++
			}
		}
		text := q("rev-parse", "HEAD") + "|" + q("status", "--porcelain") + "|" + strconv.Itoa(tracked)
		if err := os.WriteFile(filepath.Join(os.Getenv("CARGO_TARGET_DIR"), "git.txt"), []byte(text), 0o644); err != nil {
			os.Exit(1)
		}
		return
	case "say":
		// say <word> [anything...]: a compiler that prints one word
		fmt.Println(args[0])
		return
	case "--version":
		fmt.Println("teststep 1.0")
		return
	case "append":
		// append <file> <text>: adds a line to a file
		f, err := os.OpenFile(args[0], os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(1)
		}
		_, _ = f.WriteString(args[1] + "\n")
		_ = f.Close()
		return
	case "lint":
		// lint <ledger> <files...>: a per-file check; fails every file when policy/mode says strict
		appendEvent(args[0], map[string]any{"kind": "lint", "files": args[1:], "at": nowSec()})
		if mode, _ := os.ReadFile(filepath.Join("policy", "mode")); strings.TrimSpace(string(mode)) == "strict" {
			os.Exit(1)
		}
		return
	case "envdump":
		// envdump <ledger> <where> <names...>: what the step was given of each name (null if not set)
		seen := map[string]any{}
		for _, name := range args[2:] {
			if v, ok := os.LookupEnv(name); ok {
				seen[name] = v
			} else {
				seen[name] = nil
			}
		}
		appendEvent(args[0], map[string]any{"kind": "env", "where": args[1], "env": seen})
		return
	case "priority":
		// priority <ledger> <where>: the priority this step runs at, as its system numbers it
		appendEvent(args[0], map[string]any{"kind": "priority", "where": args[1], "value": priority()})
		return
	case "slowif":
		// slowif <file> <seconds>: sleeps only if the file begins "slow"
		if text, _ := os.ReadFile(args[0]); strings.HasPrefix(string(text), "slow") {
			v, _ := strconv.ParseFloat(args[1], 64)
			time.Sleep(time.Duration(v * float64(time.Second)))
		}
		return
	case "fresh":
		// fresh <ledger>: reports what Cargo reports for a crate it did not rebuild, says it has started, and
		// runs for as long as <ledger>.hold is there
		fmt.Println("       Fresh thing v0.1.0 (/somewhere/thing)")
		appendEvent(args[0], map[string]any{"kind": "step", "label": "started"})
		for {
			if _, err := os.Stat(args[0] + ".hold"); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	case "fail":
		code := 1
		if len(args) > 0 {
			if n, err := strconv.Atoi(args[0]); err == nil {
				code = n
			}
		}
		fmt.Fprintln(os.Stderr, "forced failure")
		os.Exit(code)
	case "check":
		// check <ledger> <name> <files...>
		if len(args) < 2 {
			os.Exit(2)
		}
		ledger, name, files := args[0], args[1], args[2:]
		appendEvent(ledger, map[string]any{"kind": "check", "name": name, "at": nowSec()})
		var bad []string
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err == nil && strings.Contains(string(b), "BAD") {
				bad = append(bad, f)
			}
		}
		if len(bad) > 0 {
			fmt.Println("BAD found in", strings.Join(bad, ", "))
			os.Exit(1)
		}
	case "step":
		// step <ledger> <label> <src> [sleep_s]
		if len(args) < 3 {
			os.Exit(2)
		}
		ledger, label, src := args[0], args[1], args[2]
		start := nowSec()
		text, _ := os.ReadFile(src)
		sleepS := 0.15
		if len(args) > 3 {
			if v, err := strconv.ParseFloat(args[3], 64); err == nil {
				sleepS = v
			}
		} else if v, err := strconv.ParseFloat(os.Getenv("GATE_TEST_SLEEP"), 64); err == nil {
			sleepS = v
		}
		if sleepS > 0 {
			time.Sleep(time.Duration(sleepS * float64(time.Second)))
		}
		target := os.Getenv("CARGO_TARGET_DIR")
		if target != "" {
			relDir := filepath.Join(target, "release")
			_ = os.MkdirAll(relDir, 0o755)
			_ = os.WriteFile(filepath.Join(relDir, label+".out"), text, 0o644)
			_ = os.WriteFile(filepath.Join(target, label+".out"), text, 0o644)
		}
		kind := "step"
		if os.Getenv("GATE_LANE") == "test" {
			kind = "test"
		}
		appendEvent(ledger, map[string]any{
			"kind": kind, "label": label, "start": start, "end": nowSec(),
			"jobs": os.Getenv("CARGO_BUILD_JOBS"), "tokens": os.Getenv("CARGO_MAKEFLAGS"), "build_dir": os.Getenv("CARGO_BUILD_BUILD_DIR"),
			"lease": os.Getenv("GATE_LEASE"), "lane": os.Getenv("GATE_LANE"), "target": target,
		})
		if strings.HasSuffix(label, "-b") && strings.Contains(string(text), "FAILB") {
			fmt.Println("clippy says no")
			os.Exit(1)
		}
		if kind == "test" && strings.Contains(string(text), "FAILTEST") {
			fmt.Println("test failed")
			os.Exit(1)
		}
	case "swallow":
		// swallow: asks the compiler stand-in to compile, as a build script would, and hides that it was refused
		c := exec.Command(os.Getenv("RUSTC_WRAPPER"), selfPath, "--crate-name", "forbidden")
		if err := c.Run(); err == nil {
			fmt.Println("the stand-in let a compile through")
			os.Exit(1)
		}
	case "edit":
		// edit <file> <content>
		if len(args) < 2 {
			os.Exit(2)
		}
		_ = os.MkdirAll(filepath.Dir(args[0]), 0o755)
		if err := os.WriteFile(args[0], []byte(args[1]), 0o644); err != nil {
			os.Exit(1)
		}
	case "approved-revision":
		// The test command does not mention GATE_COMMIT. Its executable reads the selected revision.
		want, err := os.ReadFile(args[0])
		selected := os.Getenv("GATE_COMMIT")
		appendEvent(args[1], map[string]any{"kind": "approved-revision", "commit": selected})
		if err != nil || selected == "" || selected != string(want) {
			fmt.Printf("selected revision %s did not pass the fixture\n", selected)
			os.Exit(1)
		}
	case "env":
		// env <outFile> <var1> [var2...]
		if len(args) < 2 {
			os.Exit(2)
		}
		var vals []string
		for _, k := range args[1:] {
			vals = append(vals, os.Getenv(k))
		}
		_ = os.WriteFile(args[0], []byte(strings.Join(vals, ":")), 0o644)
	case "spawn":
		// spawn <pidfile> <sleep_s>
		if len(args) < 2 {
			os.Exit(2)
		}
		c := exec.Command(os.Args[0], "child", args[0], args[1])
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		// Wait briefly for child to write its PID, then exit while child keeps sleeping.
		for i := 0; i < 40; i++ {
			if _, err := os.Stat(args[0]); err == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
	case "child":
		if len(args) < 2 {
			os.Exit(2)
		}
		_ = os.WriteFile(args[0], []byte(strconv.Itoa(os.Getpid())), 0o644)
		sec, _ := strconv.ParseFloat(args[1], 64)
		if sec <= 0 {
			sec = 30
		}
		time.Sleep(time.Duration(sec * float64(time.Second)))
	case "blueprint":
		// blueprint <modeFile> <args...>
		if len(args) < 1 {
			os.Exit(2)
		}
		raw, _ := os.ReadFile(args[0])
		fmt.Print(string(raw))
	default:
		fmt.Fprintln(os.Stderr, "unknown mode:", mode)
		os.Exit(2)
	}
}
