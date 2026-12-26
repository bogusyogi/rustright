package main

import "testing"

// six1Baseline is the step list the standard names nothing for; the rows below add one check or one setup step to it.
const six1Baseline = "[workspace.app]\ndir = \"app\"\n" + attack22Steps

// TestSix1SetupAndChecksRefuseGoEnvC proves a Go command that clears the caches, or sets GOFLAGS to a toolexec, is refused in the
// repository's setup and in its checks as it is in a workspace's steps; a plain vet is not.
func TestSix1SetupAndChecksRefuseGoEnvC(t *testing.T) {
	for _, row := range []struct{ when, head, want string }{
		{"a setup step that clears the Go cache", "setup = [\"go clean -cache\"]\n", "[P6]"},
		{"a check that runs go vet with a toolexec", "[[check]]\nid = \"vet\"\ncmd = \"GOFLAGS=-toolexec=x go vet ./...\"\n", "[P6]"},
		{"a check that runs a plain go vet", "[[check]]\nid = \"vet\"\ncmd = \"go vet ./...\"\n", "[]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", row.head+six1Baseline)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestSix1GoFlagsAfterGoC proves go's flags -toolexec, -exec, -overlay and -mod=mod are refused with one dash or two, after go, and
// -ldflags (the release's commit stamp) and the plain flags are not.
func TestSix1GoFlagsAfterGoC(t *testing.T) {
	for _, cmd := range []string{
		"go build --toolexec=x ./...",
		"go build -toolexec=x ./...",
		"go build -overlay=o.json ./...",
		"go build --overlay=o.json ./...",
		"go test -exec=x ./...",
		"go test --exec=x ./...",
		"go test -exec x ./...",
		"go build -mod=mod ./...",
		"go build --mod=mod ./...",
	} {
		if goProblem(cmd) == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	for _, cmd := range []string{
		"go build -ldflags=-X=main.commit=abc ./cmd/x",
		"go build -trimpath -o out ./...",
		"go test -count=1 ./...",
	} {
		if why := goProblem(cmd); why != "" {
			t.Errorf("%q is refused: %s", cmd, why)
		}
	}
}

// TestSix1GoToolchainLocalC proves GOTOOLCHAIN=local, the value Gate sets itself, is allowed, and any other value is refused.
func TestSix1GoToolchainLocalC(t *testing.T) {
	if why := goProblem("GOTOOLCHAIN=local go build ./..."); why != "" {
		t.Errorf("GOTOOLCHAIN=local is refused: %s", why)
	}
	for _, cmd := range []string{"GOTOOLCHAIN=go1.99.0 go build ./...", "GOTOOLCHAIN=auto go build ./..."} {
		if goProblem(cmd) == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
}

// TestSix1CommentsAreNotCompilesC proves a push workflow whose comment names a compile is not C2, and one whose run line compiles is.
func TestSix1CommentsAreNotCompilesC(t *testing.T) {
	for _, row := range []struct{ when, run, want string }{
		{"a comment that names go test", "# go test ./... is run by the gate, not here\n      - run: echo hi", "[]"},
		{"a comment that names cargo build", "      - run: echo hi # cargo build runs elsewhere", "[]"},
		{"a run line that runs go test", "      - run: go test ./...", "[C2]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", six1Baseline)
			r.write(".github/workflows/nightly.yml", "on:\n  push:\n    branches: [main]\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      "+row.run+"\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestSix1CargoReleaseNeedsExecuteC proves cargo release is a publish only with --execute or -x: without either it is a dry run.
func TestSix1CargoReleaseNeedsExecuteC(t *testing.T) {
	for cmd, want := range map[string]bool{
		"cargo release patch":                                false,
		"cargo release patch --execute":                      true,
		"cargo release patch -x":                             true,
		"cargo +stable release minor --execute --no-confirm": true,
	} {
		if got := publishes(cmd) != ""; got != want {
			t.Errorf("publishes(%q) = %v, want %v", cmd, got, want)
		}
	}
}
