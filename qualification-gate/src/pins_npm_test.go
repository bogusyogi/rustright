package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestNPMDeclarationsPreserveFormattingAndAliases(t *testing.T) {
	src := "{\r\n  \"name\": \"@rightkit/not-a-dependency\",\r\n  \"dependencies\": { \"@rightkit/theme\" : \"^0.4.0\", \"alias\": \"npm:@rightkit/qa@0.8.0\", \"other\": \"1.0.0\" },\r\n  \"devDependencies\": { \"@rightkit/lint\": \"~0.2.3\" },\r\n  \"optionalDependencies\": { \"@rightkit/optional\": \"1.0.0\" },\r\n  \"peerDependencies\": { \"@rightkit/peer\": \"^2.0.0\" },\r\n  \"pnpm\": { \"overrides\": { \"@rightkit/theme\": \"0.4.0\" } }\r\n}\r\n"
	want := strings.NewReplacer(
		"\"^0.4.0\"", "\"^0.4.1\"",
		"npm:@rightkit/qa@0.8.0", "npm:@rightkit/qa@0.8.1",
		"\"~0.2.3\"", "\"~0.2.4\"",
		"\"@rightkit/optional\": \"1.0.0\"", "\"@rightkit/optional\": \"1.0.1\"",
		"\"^2.0.0\"", "\"^2.0.1\"",
		"\"@rightkit/theme\": \"0.4.0\"", "\"@rightkit/theme\": \"0.4.1\"",
	).Replace(src)
	got, err := refreshNPMDeclarations("app/package.json", src, map[string]string{
		"@rightkit/theme": "0.4.1", "@rightkit/qa": "0.8.1", "@rightkit/lint": "0.2.4",
		"@rightkit/optional": "1.0.1", "@rightkit/peer": "2.0.1",
	})
	if err != nil || got != want {
		t.Fatalf("refresh err=%v\ngot %q\nwant %q", err, got, want)
	}
	wantPins := []pin{
		{lock: "app/package.json", kind: "npm", name: "@rightkit/theme", version: "0.4.0", direct: true},
		{lock: "app/package.json", kind: "npm", name: "@rightkit/qa", version: "0.8.0", direct: true},
		{lock: "app/package.json", kind: "npm", name: "@rightkit/lint", version: "0.2.3", direct: true},
		{lock: "app/package.json", kind: "npm", name: "@rightkit/optional", version: "1.0.0", direct: true},
		{lock: "app/package.json", kind: "npm", name: "@rightkit/peer", version: "2.0.0", direct: true},
		{lock: "app/package.json", kind: "npm", name: "@rightkit/theme", version: "0.4.0", direct: true},
	}
	if pins := npmDeclarations("app/package.json", src); !reflect.DeepEqual(pins, wantPins) {
		t.Fatalf("pins = %#v, want %#v", pins, wantPins)
	}
}

func TestNPMDeclarationsRefuseUnresolvedOrInvalidInput(t *testing.T) {
	for _, src := range []string{
		`{"dependencies":{"@rightkit/theme":"workspace:*"}}`,
		`{"dependencies":{"@rightkit/theme":"catalog:"}}`,
		`{"dependencies":{"alias":"npm:@rightkit/theme@latest"}}`,
		`{"dependencies":{"alias":"npm:@rightkit/theme"}}`,
		`{"dependencies":{"@rightkit/theme":"file:../theme"}}`,
		`{"dependencies":{"@rightkit/theme":"0.4.0"}`,
		`{"dependencies":{"@rightkit/theme":"0.4.0","@rightkit/theme":"0.3.0"}}`,
	} {
		t.Run(src, func(t *testing.T) {
			pins := npmDeclarations("package.json", src)
			if len(pins) == 0 || pins[0].source == "" {
				t.Fatalf("unresolved dependency must be visible to admission: %#v", pins)
			}
			got, err := refreshNPMDeclarations("package.json", src, map[string]string{"@rightkit/theme": "0.4.1"})
			if err == nil || got != src {
				t.Fatalf("unsafe update: got %q, err %v", got, err)
			}
		})
	}
}

func TestNPMDeclarationsOnlyChangesNamedPackages(t *testing.T) {
	src := `{"scripts":{"echo":"@rightkit/theme"},"dependencies":{"@rightkit/theme":"0.4.0","@rightkit/qa":"0.8.0","other":"0.4.0"}}`
	got, err := refreshNPMDeclarations("package.json", src, map[string]string{"@rightkit/theme": "0.4.1"})
	want := strings.Replace(src, `"@rightkit/theme":"0.4.0"`, `"@rightkit/theme":"0.4.1"`, 1)
	if err != nil || got != want {
		t.Fatalf("got %q, err %v, want %q", got, err, want)
	}
	if _, err := refreshNPMDeclarations("package.json", src, map[string]string{"@rightkit/theme": "not-a-version"}); err == nil {
		t.Fatal("accepted invalid published version")
	}
}

func TestNPMDeclarationsWorkspaceOverrides(t *testing.T) {
	src := "packages:\r\n  - apps/*\r\noverrides:\r\n  \"@rightkit/theme\": 0.4.0 # preserve comment\r\n  'parent>@rightkit/qa': '^0.8.0'\r\n  other: 0.4.0\r\nonlyBuiltDependencies:\r\n  - '@rightkit/not-an-override'\r\n"
	want := strings.NewReplacer("0.4.0 #", "0.4.1 #", "'^0.8.0'", "'^0.8.1'").Replace(src)
	got, err := refreshNPMDeclarations("pnpm-workspace.yaml", src, map[string]string{"@rightkit/theme": "0.4.1", "@rightkit/qa": "0.8.1"})
	if err != nil || got != want {
		t.Fatalf("got %q, err %v, want %q", got, err, want)
	}
	pins := npmDeclarations("pnpm-workspace.yaml", src)
	wantPins := []pin{
		{lock: "pnpm-workspace.yaml", kind: "npm", name: "@rightkit/theme", version: "0.4.0", direct: true},
		{lock: "pnpm-workspace.yaml", kind: "npm", name: "@rightkit/qa", version: "0.8.0", direct: true},
	}
	if !reflect.DeepEqual(pins, wantPins) {
		t.Fatalf("pins = %#v, want %#v", pins, wantPins)
	}
}

func TestNPMDeclarationsWorkspaceOverridesRefuseUnsupported(t *testing.T) {
	for _, src := range []string{
		"overrides: {\"@rightkit/theme\": \"0.4.0\"}\n",
		"overrides:\n  '@rightkit/theme': '$other'\n",
		"overrides:\n  '@rightkit/theme': {foo: bar}\n",
	} {
		pins := npmDeclarations("pnpm-workspace.yaml", src)
		if len(pins) == 0 || pins[0].source == "" {
			t.Fatalf("unsupported override must be visible to admission: %#v", pins)
		}
		got, err := refreshNPMDeclarations("pnpm-workspace.yaml", src, map[string]string{"@rightkit/theme": "0.4.1"})
		if err == nil || got != src {
			t.Fatalf("unsafe update: got %q, err %v", got, err)
		}
	}
}

func TestNPMAgeExclusionsFollowOnlyExplicitRightKitPins(t *testing.T) {
	src := "minimumReleaseAge: 1440\r\nminimumReleaseAgeExclude:\r\n" +
		"  - '@rightkit/react-shell@0.7.2 || 0.8.1' # first party\r\n" +
		"  - \"@rightkit/theme@0.4.0\"\r\n  - 'external@0.1.0'\r\n" +
		"  - '@rightkit/frozen@^1.0.0'\r\n" +
		"trustPolicy: no-downgrade\r\ntrustPolicyExclude:\r\n  - '@rightkit/react-shell@0.7.2'\r\n" +
		"overrides:\r\n  '@rightkit/react-shell': '0.8.1'\r\n"
	f := "hub/pnpm-workspace.yaml"
	updates := map[string]string{"@rightkit/react-shell": "0.9.6", "@rightkit/theme": "0.4.0", "@rightkit/new": "0.2.1", "external": "0.1.1", "@rightkit/frozen": "1.2.0"}
	want := strings.NewReplacer("0.8.1' # first", "0.8.1 || 0.9.6' # first", ": '0.8.1'", ": '0.9.6'").Replace(src)
	got, err := refreshNPMDeclarations(f, src, updates)
	if err != nil || got != want {
		t.Fatalf("versioned age exception lost or trust settings changed: %v\n%s", err, got)
	}
	if again, err := refreshNPMDeclarations(f, got, updates); err != nil || again != want {
		t.Fatalf("repeated refresh changed the policy: %v\n%s", err, again)
	}
	for _, text := range []string{"minimumReleaseAge: 1440\n", "minimumReleaseAgeExclude:\n  - '@rightkit/*'\n", "minimumReleaseAgeExclude:\n  - '@rightkit/theme@0.4.0'\n", "trustPolicyExclude:\n  - '@rightkit/react-shell@0.7.2'\n"} {
		if got, err := refreshNPMDeclarations(f, text, updates); err != nil || got != text {
			t.Errorf("unexpected change: %v\n%s", err, got)
		}
	}
}
