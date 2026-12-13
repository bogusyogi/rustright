package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGoBinaryUsesGateTargetForBothSteps(t *testing.T) {
	const rel = ".gate-go/owner.test.exe"
	b := Step{Cmd: "go test -c -o " + rel + " ./owner", Outputs: []string{rel}}
	ws := Workspace{ID: "qa-go", Kind: "go", B: []Step{b}}
	root := filepath.Join(t.TempDir(), "space & symbol")
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	argv, err := ws.goTestArgs("b", b.Cmd, b.Outputs, root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, filepath.FromSlash(rel))
	if argv[4] != want || argv[5] != "./owner" {
		t.Fatal(argv)
	}
	if _, err := ws.goTestArgs("test", rel, nil, root); err == nil {
		t.Fatal("missing executable accepted")
	}
	if err := os.WriteFile(want, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	argv, err = ws.goTestArgs("test", rel+" -test.v=test2json", nil, root)
	if err != nil || argv[0] != want || argv[1] != "-test.v=test2json" {
		t.Fatal(argv, err)
	}
	for _, bad := range []string{"../owner.test.exe", ".gate-go/../owner.test.exe", ".gate-go/nested/b.test.exe", ".gate-go/other.test.exe", "C:/owner.test.exe"} {
		if _, err := ws.goTestArgs("b", "go test -c -o "+bad+" ./owner", b.Outputs, root); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err := ws.goTestArgs("test", ".gate-go/other.test.exe", nil, ""); err == nil {
		t.Fatal("undeclared executable accepted")
	}
	ws.B = append(ws.B, b)
	if _, err := ws.goTestArgs("test", rel, nil, ""); err == nil {
		t.Fatal("ambiguous producer accepted")
	}
}

func TestGoBinaryRefusesRedirects(t *testing.T) {
	const rel = ".gate-go/owner.test.exe"
	ws := Workspace{Kind: "go"}
	target := t.TempDir()
	link := filepath.Join(target, ".gate-go")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skip(err)
	}
	if _, err := ws.goTestArgs("b", "go test -c -o "+rel+" ./owner", []string{rel}, target); err == nil {
		t.Fatal("symlinked parent accepted")
	}
}

func TestPortableExecutableOutput(t *testing.T) {
	for rel, want := range map[string]string{"release/host{exe}": "release/host" + exeSuffix, "release/data": "release/data", "release/host.exe": "release/host.exe"} {
		if got := executableOutput(rel); got != want {
			t.Errorf("%s became %s", rel, got)
		}
	}
}
