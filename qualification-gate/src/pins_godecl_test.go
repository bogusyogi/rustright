package main

import (
	"strconv"
	"strings"
	"testing"
)

func TestRefreshGoDeclarations(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/qa/go"
	const old = "v0.0.0-20261227061932-a41a08420852"
	const newest = "v0.0.0-20261228123456-123456789abc"
	for _, tc := range []struct {
		name, file, input, want string
	}{
		{
			"single require keeps comments & CRLF", "qa/go/go.mod",
			"module example.com/app\r\nrequire  " + module + "\t" + old + " // indirect\r\nrequire example.com/other v1.2.3\r\n",
			"module example.com/app\r\nrequire  " + module + "\t" + newest + " // indirect\r\nrequire example.com/other v1.2.3\r\n",
		},
		{
			"require block", "go.mod",
			"require (\n\t" + module + " " + old + " // indirect\n\texample.com/other v1.0.0\n)\n",
			"require (\n\t" + module + " " + newest + " // indirect\n\texample.com/other v1.0.0\n)\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := refreshGoDeclarations(tc.file, tc.input, map[string]string{module: newest})
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestRefreshGoTools(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/right-stage"
	const old = "01c9cb000e2770f49f3fa35e6606766b6076bf5e"
	const newest = "v0.0.0-20261228123456-123456789abc"
	input := "# go run " + module + "@" + old + "\r\n[workspace.app]\r\n" +
		"build = [\"go run " + module + "@" + old + " app.json\"]\r\n" +
		"description = \"go run " + module + "@" + old + "\"\r\n" +
		"tests = [\"\"\"\r\ngo run " + module + "@" + old + " --check\r\n\"\"\"]\r\n"
	want := strings.Replace(input, "build = [\"go run "+module+"@"+old, "build = [\"go run "+module+"@"+newest, 1)
	want = strings.Replace(want, "\r\ngo run "+module+"@"+old+" --check", "\r\ngo run "+module+"@"+newest+" --check", 1)
	got, err := refreshGoDeclarations(".gate.toml", input, map[string]string{module: newest})
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestRefreshGoRejectsOverridesAndInvalidVersions(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/qa/go"
	const old = "v0.1.0"
	const newest = "v0.2.0"
	for _, tc := range []struct {
		name, input, latest string
	}{
		{"local replacement", "require " + module + " " + old + "\nreplace " + module + " => ../rightkit\n", newest},
		{"version replacement", "require " + module + " " + old + "\nreplace " + module + " " + old + " => example.com/fork v0.1.0\n", newest},
		{"invalid target", "require " + module + " " + old + "\n", "not-a-version"},
		{"revision target", "require " + module + " " + old + "\n", "123456789abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := refreshGoDeclarations("go.mod", tc.input, map[string]string{module: tc.latest})
			if err == nil || got != tc.input {
				t.Fatalf("unsafe edit returned %q, %v; expected original & error", got, err)
			}
		})
	}
}

func TestRefreshGoToolsInSameScript(t *testing.T) {
	const first = "github.com/bogusyogi/rightkit/right-stage"
	const second = "github.com/bogusyogi/rightkit/right-xcframework"
	const old = "01c9cb000e2770f49f3fa35e6606766b6076bf5e"
	const v1 = "v0.6.0"
	const v2 = "v0.7.0"
	input := "[workspace.app]\nbuild = [\"\"\"\ngo run " + first + "@" + old + " x\n" +
		"go run " + second + "@" + old + " y\n\"\"\"]\n"
	want := strings.Replace(input, first+"@"+old, first+"@"+v1, 1)
	want = strings.Replace(want, second+"@"+old, second+"@"+v2, 1)
	got, err := refreshGoDeclarations(".gate.toml", input, map[string]string{first: v1, second: v2})
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestRefreshGoRejectsReplacementOfNewVersion(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/qa/go"
	input := "require " + module + " v0.1.0\nreplace " + module + " v0.2.0 => ../fork\n"
	got, err := refreshGoDeclarations("go.mod", input, map[string]string{module: "v0.2.0"})
	if err == nil || got != input {
		t.Fatalf("unsafe edit returned %q, %v; expected original & error", got, err)
	}
}

func TestRefreshGoRejectsAmbiguousToolSpelling(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/right-stage"
	input := "[workspace.app]\nbuild = [\"go run " + module + "@v0.1.0 --note " + module + "@v0.1.0\"]\n"
	got, err := refreshGoDeclarations(".gate.toml", input, map[string]string{module: "v0.2.0"})
	if err == nil || got != input {
		t.Fatalf("ambiguous edit returned %q, %v; expected original & error", got, err)
	}
}

func TestRefreshGoChainedTools(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/right-stage"
	input := "[workspace.app]\nbuild = [\"echo ready && go run " + module + "@v0.1.0 app.json\"]\n" +
		"tests = [\"echo 'x && go run " + module + "@v0.2.0'\"]\n"
	want := strings.Replace(input, "&& go run "+module+"@v0.1.0", "&& go run "+module+"@v0.3.0", 1)
	got, err := refreshGoDeclarations(".gate.toml", input, map[string]string{module: "v0.3.0"})
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestToolPinsReadShellCommandBoundaries(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/right-stage"
	input := "[workspace.app]\nbuild = [\"\"\"\n" +
		"echo 'x && go run " + module + "@v0.1.0' && go run " + module + "@v0.2.0 x; " +
		"go install -trimpath " + module + "@v0.3.0 | echo done # go run " + module + "@v0.4.0\n" +
		"# go run " + module + "@v0.5.0\n\"\"\"]\n"
	got := toolPins(".gate.toml", input)
	if len(got) != 2 || got[0].version != "v0.2.0" || got[1].version != "v0.3.0" {
		t.Fatalf("got %#v; want only the two executable tool pins", got)
	}
}

func TestGoPinQuoted(t *testing.T) {
	const module = "github.com/bogusyogi/rightkit/right-stage"
	t.Run("quoted requirement", func(t *testing.T) {
		input := "module example.com/app\r\nrequire \"" + module + "\" \"v0.1.0\" // indirect\r\n"
		got := goModPins("go.mod", input)
		if len(got) != 1 || got[0].name != module || got[0].version != "v0.1.0" || got[0].direct {
			t.Fatalf("quoted requirement not discovered: %#v", got)
		}
		want := strings.Replace(input, "\"v0.1.0\"", "\"v0.2.0\"", 1)
		updated, err := refreshGoDeclarations("go.mod", input, map[string]string{module: "v0.2.0"})
		if err != nil || updated != want {
			t.Fatalf("got %q, %v; want %q", updated, err, want)
		}
	})
	t.Run("quoted replacement", func(t *testing.T) {
		input := "require " + module + " v0.1.0\nreplace (\n \"" + module + "\" \"v0.1.0\" => \"../fork dir\"\n)\n"
		got := goModPins("go.mod", input)
		if len(got) != 1 || got[0].source != "replace ../fork dir" {
			t.Fatalf("quoted replacement not detected: %#v", got)
		}
		updated, err := refreshGoDeclarations("go.mod", input, map[string]string{module: "v0.2.0"})
		if err == nil || updated != input {
			t.Fatalf("unsafe update: %q, %v", updated, err)
		}
	})
	t.Run("quoted target replacement", func(t *testing.T) {
		input := "require " + module + " v0.1.0\nreplace \"" + module + "\" \"v0.2.0\" => ../fork\n"
		updated, err := refreshGoDeclarations("go.mod", input, map[string]string{module: "v0.2.0"})
		if err == nil || updated != input {
			t.Fatalf("unsafe update: %q, %v", updated, err)
		}
	})
}

func TestToolPinsQuotedAndGlobalFlags(t *testing.T) {
	const tool = "github.com/bogusyogi/rightkit/right-stage"
	for _, cmd := range []string{
		"go run \"" + tool + "@v0.1.0\"",
		"go -C . run " + tool + "@v0.1.0 app",
		"go -C=qa install -trimpath '" + tool + "@v0.1.0'",
		"env GOFLAGS=-mod=readonly go -C \"a path\" run -tags \"tag one\" " + tool + "@v0.1.0",
		"echo wait && go.exe run -trimpath \"" + tool + "@v0.1.0\" --out %GATE_TARGET_DIR%",
	} {
		cfg := "[workspace.app]\nbuild = [" + strconv.Quote(cmd) + "]\n"
		p := lockedPins(".gate.toml", cfg)
		if len(p) != 1 || p[0].name != tool || p[0].version != "v0.1.0" {
			t.Errorf("missed %q: %v", cmd, p)
			continue
		}
		got, err := refreshGoDeclarations(".gate.toml", cfg, map[string]string{tool: "v0.1.1"})
		if err != nil || got != strings.Replace(cfg, "@v0.1.0", "@v0.1.1", 1) {
			t.Errorf("%s: %v %q", cmd, err, got)
		}
	}
	for _, cmd := range []string{"echo 'go run " + tool + "@v0.1.0'", "go run -trimpath ./report " + tool + "@v0.1.0", "go run ./report --note 'go run " + tool + "@v0.1.0'"} {
		if got := goToolMatches(cmd); len(got) != 0 {
			t.Errorf("argument treated as tool: %q", cmd)
		}
	}
}
