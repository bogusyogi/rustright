package main

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// minimumMacOS is the MACOSX_DEPLOYMENT_TARGET Tauri gives its own compile: the app's minimumSystemVersion, else Tauri's default. Every step
// gets the same one. Crates that compile Objective-C are rebuilt when it changes, with all that stands on them, so an app build and
// the clippy and tests beside it rebuilt each other's crates in every run (22 December 2026). "" is a repository with no Tauri app.
func minimumMacOS(repo, sha, dir string) string {
	entries, _ := commitEntries(repo, sha)
	var confs []string
	for rel := range entries {
		if path.Base(rel) == "tauri.conf.json" && !isFixturePath(rel) {
			confs = append(confs, rel)
		}
	}
	slices.Sort(confs)                                   // the same order as before: the matches sorted, then the workspace's own app first
	slices.SortStableFunc(confs, func(a, b string) int { // the workspace's own app first
		own := func(rel string) int { return either(strings.HasPrefix(rel, cleanOrDot(dir)+"/"), 0, 1) }
		return own(a) - own(b)
	})
	if len(confs) == 0 {
		return ""
	}
	for _, rel := range []string{path.Join(path.Dir(confs[0]), "tauri.macos.conf.json"), confs[0]} {
		var conf struct {
			Bundle struct {
				MacOS struct{ MinimumSystemVersion string }
			}
		}
		text, _ := readCommitFile(repo, sha, rel)
		if json.Unmarshal([]byte(text), &conf) == nil && conf.Bundle.MacOS.MinimumSystemVersion != "" {
			return conf.Bundle.MacOS.MinimumSystemVersion
		}
	}
	return "10.13"
}

var (
	stepBreak = regexp.MustCompile(`&&|\|\||[;|\n]`)
	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]*$`)
	shellOwn  = setOf(strings.Fields("alias assoc bg break call case cd chdir cls command continue copy del dir do done echo elif else endlocal erase esac eval exec exit " +
		"export false fc fg fi for ftype function getopts goto hash if in jobs kill local md mkdir mklink move path pause popd printf prompt pushd pwd rd read readonly rem " +
		"ren rename return rmdir set setlocal shift source start test then time times title trap true type ulimit umask unalias unset until ver verify vol wait while"))
)

// missingProgram is the first program a step to run names that this machine has not got: it is told before any work, not when the step comes (L158, L192).
// A command with quotes, or a name with a path or a variable in it, is left to the shell.
func missingProgram(steps []planStep, env Env) string {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = append(exts, strings.Split(strings.ToLower(either(env["PATHEXT"] != "", env["PATHEXT"], ".com;.exe;.bat;.cmd")), ";")...)
	}
	for _, step := range steps {
		if !step.Run {
			continue
		}
		parts := []string{step.Cmd}
		if !strings.ContainsAny(step.Cmd, "\"'`(") {
			parts = stepBreak.Split(step.Cmd, -1)
		}
		for _, part := range parts {
			words := strings.Fields(part)
			for len(words) > 0 && strings.Contains(words[0], "=") {
				words = words[1:]
			}
			if len(words) == 0 || !plainName.MatchString(words[0]) || shellOwn[strings.ToLower(words[0])] {
				continue
			}
			if !slices.ContainsFunc(filepath.SplitList(env["PATH"]), func(dir string) bool {
				return slices.ContainsFunc(exts, func(ext string) bool { return isFile(filepath.Join(dir, words[0]+ext)) })
			}) {
				return words[0]
			}
		}
	}
	return ""
}

// rewrittenOutputs takes back the pass of a step whose stored output a later step of the same build changed in place (L176).
func rewrittenOutputs(target string, steps []planStep, report []M) {
	for n, step := range steps {
		if len(step.Outputs) == 0 || !slices.ContainsFunc(steps[n+1:], func(later planStep) bool { return later.Run }) {
			continue
		}
		at := slices.IndexFunc(report, func(row M) bool {
			return row["name"] == step.Name && (row["status"] == "pass" || row["status"] == "cached")
		})
		files := stored(step)
		if at < 0 || files == nil {
			continue
		}
		for rel, sum := range files["sha256"].(M) {
			built := filepath.Join(target, filepath.FromSlash(rel))
			if isFile(built) && !strings.HasPrefix(fmt.Sprint(sum), "link to ") && fileDigest(built) != sum {
				remove(cachePath(step.Key))
				report[at]["status"], report[at]["reason"] = "fail", "rewritten-output"
				report[at]["tail"] = "a later step changed " + rel + ", which this step made and the gate had stored: one step makes a file"
				break
			}
		}
	}
}

var (
	shellCaret    = strings.NewReplacer("^", "", `"`, "", "'", "")    // cmd's escape, and quotes that the shell takes away from a word
	shellEnds     = strings.NewReplacer("`", " ", "<", " ", ">", " ") // A20-3: a backtick or a redirection ends a word, so npm publish>log.txt is a publish
	shellJoin     = regexp.MustCompile(`\\\r?\n`)
	shellWhich    = regexp.MustCompile(`\$\(\s*which\s+([^)\s]+)\s*\)`)
	shellProgram  = regexp.MustCompile(`(^|&&|\|\||[;&|(\n])(\s*(?:[a-z_][a-z0-9_]*=\S*\s+)*)([^\s;&|()]+)`)
	shellSegments = regexp.MustCompile(`&&|\|\||[;&|()\n]`)
)

// shellRead is a command as the shell reads it, before any rule looks at it: quotes and cmd's ^ are gone, a backtick or a redirection ends a word, a line that ends in a
// backslash is joined, $(which x) is x, the letters are lower case, and each program keeps neither its folder nor .exe or .cmd.
// A script file or an npm script that publishes is not seen in the text; that is a separate problem.
func shellRead(cmd string) string {
	text := strings.ToLower(shellEnds.Replace(shellCaret.Replace(shellWhich.ReplaceAllString(shellJoin.ReplaceAllString(cmd, " "), "$1"))))
	return shellProgram.ReplaceAllStringFunc(text, func(m string) string {
		sub := shellProgram.FindStringSubmatch(m)
		word := sub[3]
		if i := strings.LastIndexAny(word, `/\`); i >= 0 {
			word = word[i+1:]
		}
		return sub[1] + sub[2] + strings.TrimSuffix(strings.TrimSuffix(word, ".exe"), ".cmd")
	})
}

// cargoRun is one Cargo command inside a step, however the step wraps or chains it.
type cargoRun struct {
	before, verb string
	args         []string
	tail         []string // what follows `--`: the compiler's flags for rustc, rustdoc and clippy, the program's words for test and run (six2)
}

var cargoCall = regexp.MustCompile(`(?:^|[\s"'(;&|/\\])cargo(?:\.exe)?["']?((?:[ \t]+[^\s&|;]+)+)`) // A9-1: a line end ends the command; shellRead has already joined a backslash-newline

// cargoValueFlags are Cargo's flags that take the next word as their value when written without "=": that word is no verb.
var cargoValueFlags = setOf(strings.Fields("-c -f -j -p -z --bench --benches --bin --bins --build-dir --color --config --edition --example --examples " +
	"--exclude --features --index --jobs --lockfile-path --manifest-path --message-format --out-dir --package --profile --registry --target --target-dir --test --tests"))

// cargoRuns reads each Cargo command of a shell-read command: its verb is the first word that is neither a flag nor a flag's value.
func cargoRuns(cmd string) (runs []cargoRun) {
	for _, m := range cargoCall.FindAllStringSubmatchIndex(cmd, -1) {
		run := cargoRun{before: cmd[:m[0]]}
		value, after := false, false
		for _, arg := range strings.Fields(cmd[m[2]:m[3]]) {
			arg = strings.Trim(arg, `"'`)
			if after || arg == "--" {
				after = true
				if arg != "--" {
					run.tail = append(run.tail, arg)
				}
				continue
			}
			run.args = append(run.args, arg)
			switch {
			case value:
				value = false
			case run.verb != "" || strings.HasPrefix(arg, "+"):
			case strings.HasPrefix(arg, "-"):
				value = cargoValueFlags[arg]
			default:
				run.verb = arg
			}
		}
		runs = append(runs, run)
	}
	return runs
}

var (
	cargoCompiles = setOf(strings.Fields("build b test t clippy check c doc d rustc bench run r install nextest"))
	cargoOnly     = setOf(strings.Fields("build b clippy check c doc d rustc install")) // compiles and nothing else
	leavesFolder  = regexp.MustCompile(`(?:^|[\s;&|(])(?:cd|chdir|pushd)\s`)
	ownFolder     = regexp.MustCompile(`(?i)\b(?:CARGO_TARGET_DIR|CARGO_BUILD_TARGET_DIR|CARGO_BUILD_BUILD_DIR)\s*=`)
	cargoVariable = regexp.MustCompile(`(?i)\bCARGO_[A-Za-z0-9_]*\s*=`) // P122: any Cargo variable set on the command's line, or before it in the step
	// rustcVariable sets what rustc compiles, as the CARGO_ variables do (attack 21, 26 December 2026).
	rustcVariable = regexp.MustCompile(`(?i)\b(?:RUSTFLAGS|RUSTDOCFLAGS|RUSTC_BOOTSTRAP|RUSTC_WRAPPER|RUSTC_WORKSPACE_WRAPPER|RUSTC)\s*=`)
)

// cargoTailC is the compiler flag a rustc, rustdoc or clippy command passes after `--` that the gate refuses, or "": -C, -Z, --cfg,
// --check-cfg, -L and -l (shellRead has lower-cased them). Clippy's lint flags -D, -W, -A and -F stay. What test and run pass to the
// program is never read (six2, 26 December 2026).
func cargoTailC(run cargoRun) string {
	if !slices.Contains([]string{"rustc", "rustdoc", "clippy"}, run.verb) {
		return ""
	}
	for _, arg := range run.tail {
		for _, flag := range []string{"-c", "-z", "-l"} {
			if strings.HasPrefix(arg, flag) {
				return map[string]string{"-c": "-C", "-z": "-Z", "-l": "-L or -l"}[flag]
			}
		}
		for _, flag := range []string{"--cfg", "--check-cfg"} {
			if strings.HasPrefix(arg, flag) {
				return flag
			}
		}
	}
	return ""
}

// cargoTailWayC is the way out of a compiler flag after `--` that the gate refuses (six3, 26 December 2026): the standard accepts no
// compiler flag and a profile only as strip = "symbols", so -C and -Z have none in the repository; a cfg is a feature; a link path is a build script's.
func cargoTailWayC(flag string) string {
	switch flag {
	case "-C", "-Z":
		return "the standard accepts no compiler flag, and a profile in Cargo.toml is limited to strip = \"symbols\": drop it"
	case "-L or -l":
		return "a build script (build.rs) that prints the link path with cargo:rustc-link-search, or a link name with cargo:rustc-link-lib"
	}
	return "declare what it switches on as `features` under [workspace.<id>] in .gate.toml, with the cfg in the source"
}

// cargoCapC is a lint cap or a blanket allow after `--` that makes the lint say nothing: --cap-lints, -A warnings, --allow warnings
// (six3, 26 December 2026), or "".
func cargoCapC(run cargoRun) string {
	if !slices.Contains([]string{"rustc", "rustdoc", "clippy"}, run.verb) {
		return ""
	}
	for n, arg := range run.tail {
		switch {
		case strings.HasPrefix(arg, "--cap-lints"):
			return "--cap-lints"
		case arg == "-awarnings" || arg == "--allow=warnings":
			return "-A warnings"
		case (arg == "-a" || arg == "--allow") && n+1 < len(run.tail) && run.tail[n+1] == "warnings":
			return "-A warnings"
		}
	}
	return ""
}

// cargoFolderC is why a Cargo command names another folder than the workspace's: cargo -C DIR, or a --manifest-path that leaves
// the folder (six2, 26 December 2026). "" when it stays in the folder.
func cargoFolderC(run cargoRun) string {
	for n, arg := range run.args {
		if arg == "-c" || strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--") {
			return "changes folder before it runs Cargo (cargo -C): name the folder as the workspace's 'dir'"
		}
		value := ""
		switch {
		case arg == "--manifest-path" && n+1 < len(run.args):
			value = run.args[n+1]
		case strings.HasPrefix(arg, "--manifest-path="):
			value = strings.TrimPrefix(arg, "--manifest-path=")
		}
		if strings.Contains(value, "..") || strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\`) || len(value) > 1 && value[1] == ':' {
			return "points Cargo at a manifest outside the workspace's folder (--manifest-path " + value + "): name the folder as the workspace's 'dir'"
		}
	}
	return ""
}

// cargoProblem is why a step's Cargo commands are not allowed, or "": each command of a chain is read, under any of Cargo's names for it (L163, L175, LR10-9).
func cargoProblem(cmd, class string) string {
	for _, run := range cargoRuns(shellRead(cmd)) {
		release, folder, toolchain, flag := false, false, false, false
		for n, arg := range run.args {
			next := either(n+1 < len(run.args), run.args[min(n+1, len(run.args)-1)], "")
			release = release || arg == "--release" || arg == "-r" || arg == "--profile=release" || arg == "--profile" && next == "release"
			folder = folder || strings.HasPrefix(arg, "--target-dir") || strings.HasPrefix(arg, "--build-dir") || strings.HasPrefix(arg, "build.target-dir") || strings.HasPrefix(arg, "build.build-dir")
			toolchain = toolchain || strings.HasPrefix(arg, "+")
			flag = flag || strings.HasPrefix(arg, "--config") || strings.HasPrefix(arg, "-j") || strings.HasPrefix(arg, "--jobs") || strings.HasPrefix(arg, "-z") // Cargo's -Z: shellRead has lower-cased the command
		}
		switch {
		case run.verb == "clean":
			return "deletes what the machine has built (cargo clean)"
		case folder || ownFolder.MatchString(run.before):
			return "names a build folder of its own: the machine has one"
		case cargoVariable.MatchString(run.before):
			return "sets a Cargo variable of its own: the gate sets the job count (80% of the cores, util.go jobsFor) and the build folder itself (broker.go), so remove the variable and let the gate set it"
		case rustcVariable.MatchString(run.before):
			return "sets a rustc variable (RUSTFLAGS, RUSTC, RUSTC_WRAPPER or RUSTC_BOOTSTRAP) that changes what is compiled, and the standard accepts no compiler flag in a step or in the repository: declare what it switched on as a feature: `features` under [workspace.<id>] in .gate.toml, with the cfg in the source"
		case cargoCapC(run) != "":
			return "passes " + cargoCapC(run) + " to the compiler after `--`: the lint says nothing for the whole crate; name the lints it allows, as the standard's R6 does for the sources"
		case cargoTailC(run) != "":
			return "passes " + cargoTailC(run) + " to the compiler after `--`: compiler flags are the gate's; " + cargoTailWayC(cargoTailC(run))
		case cargoFolderC(run) != "":
			return cargoFolderC(run)
		case toolchain:
			return "names a toolchain of its own: the pin is rust-toolchain.toml"
		case flag:
			return "passes --config, -j or -Z: -j takes cores that are the gate's to give (80% of them, util.go jobsFor), so drop it and the gate sets the count; --config can change what is compiled, so put that setting in the repository's committed Cargo configuration; -Z has no way out in the repository, as the standard accepts no unstable flag"
		case run.verb == "package":
			return "packages a crate, which compiles it outside the build folder"
		case leavesFolder.MatchString(run.before):
			return "changes folder before it runs Cargo: name the folder as the workspace's 'dir'"
		case class == "test" && cargoOnly[run.verb]:
			return "compiles in a test step, which holds no turn in the machine's compile line: move it to 'build'"
		case class == "setup" && run.verb == "install": // a setup step installs a tool, as before P122 judged setup steps at all (L159)
			continue
		case cargoCompiles[run.verb] && !release:
			return "compiles outside the release profile, so every crate is built a second time: add --release"
		}
	}
	return ""
}

// goMisuse is a Go command that clears the machine's Go caches, sets Go's environment or runs a -toolexec program (P127).
var goMisuse = regexp.MustCompile(`(?:^|[\s;&|(])go\s+(?:clean\b|env\s+-[wu]\b|[^;&|]*\s--?(?:toolexec|exec|overlay|mod=mod)\b)`) // one dash or two (six, 26 December 2026)

// goEnvMisuse sets GOFLAGS to a flag that changes what is compiled or runs a program, before go (attack 22, 26 December 2026).
// GOOS, GOARCH and CGO_ENABLED are not read here.
var goEnvMisuse = regexp.MustCompile(`(?i)\bGOFLAGS\s*=(?:"[^"]*?|'[^']*?|[^\s"']*?)-(?:toolexec|exec|overlay|mod=mod|ldflags)\b`)

// goToolchain is the GOTOOLCHAIN a command sets; Gate sets local itself (config.go), and any other names a toolchain of its own.
var goToolchain = regexp.MustCompile(`(?i)\bGOTOOLCHAIN\s*=\s*["']?([^\s;&|"']*)`) // the value without its quotes (six3)

// goProblem is why a step's Go command is not allowed, or "" (P127).
func goProblem(cmd string) string {
	if goMisuse.MatchString(shellRead(cmd)) {
		return "clears the machine's Go caches, sets Go's environment or runs a -toolexec, -exec, -overlay or -mod=mod program: none of these is a step's"
	}
	if goEnvMisuse.MatchString(cmd) {
		return "sets GOFLAGS to a -toolexec, -exec, -overlay, -mod=mod or -ldflags: those change what is compiled or which program runs, and none is a step's"
	}
	for _, m := range goToolchain.FindAllStringSubmatch(cmd, -1) {
		if !strings.EqualFold(m[1], "local") {
			return "names a GOTOOLCHAIN other than local: the Go toolchain is the repository's pin, and the gate sets local"
		}
	}
	return ""
}
