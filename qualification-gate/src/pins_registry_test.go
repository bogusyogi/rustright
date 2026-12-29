package main

import (
	"context"
	"strings"
	"testing"
)

func TestRightKitRegistryRejectsOtherSources(t *testing.T) {
	for _, source := range []string{
		"https://github.com/other/rightkit.git",
		"https://github.com.evil.test/bogusyogi/rightkit",
		"https://user@github.com/bogusyogi/rightkit",
		"https://github.com:443/bogusyogi/rightkit",
		"https://github.com/bogusyogi/rightkit?token=x",
		"https://github.com/bogusyogi/rightkit/other",
	} {
		if _, ok := rightKitSwiftURL(source); ok {
			t.Errorf("accepted noncanonical Swift repository %q", source)
		}
	}
	for _, source := range []string{
		"https://github.com/bogusyogi/rightkit.git",
		"https://github.com/Orthic-Labs/rightkit",
	} {
		if _, ok := rightKitSwiftURL(source); !ok {
			t.Errorf("rejected canonical Swift repository %q", source)
		}
	}
	for _, p := range []pin{
		{kind: "swift", name: "rightkit", source: "https://github.com/other/rightkit"},
		{kind: "go", name: "github.com/other/rightkit"},
		{kind: "go", name: "github.com/bogusyogi/rightkit/../other"},
		{kind: "tool", name: "github.com/bogusyogi/rightkit/tool", version: "branch"},
	} {
		if got := askRegistry(context.Background(), p); got.why == "" {
			t.Errorf("queried an untrusted source: %+v", p)
		}
	}
}

func TestRegistryVersionEvidenceDoesNotInventWithdrawalOrCompatibility(t *testing.T) {
	for _, tc := range []struct {
		p    pin
		s    published
		want string
	}{
		{pin{kind: "crate", version: "0.9.8"}, published{offered: []string{"0.9.9"}, complete: true}, "not-checked"},
		{pin{kind: "crate", version: "0.9.8"}, published{offered: []string{"0.9.8", "0.9.9"}, withdrawn: map[string]bool{"0.9.8": true}, complete: true}, "withdrawn"},
		{pin{kind: "go", version: "v1.2.3"}, published{offered: []string{"v1.2.4"}, latest: "v1.2.4"}, "behind"},
		{pin{kind: "npm", version: "0.5.0"}, published{offered: []string{"0.4.0", "0.5.0"}, latest: "0.4.0", complete: true}, "different"},
		{pin{kind: "tool", version: "abcdef123456"}, published{latest: "v0.6.1", resolved: "v0.6.1"}, "current"},
		{pin{kind: "tool", version: "abcdef123456"}, published{latest: "v0.6.1", resolved: "v0.6.2"}, "different"},
	} {
		row := judgePin(tc.p, tc.s)
		if str(row, "status") != tc.want || row["latest_compatible"] != nil {
			t.Errorf("%+v: got %v, want %s without a compatibility claim", tc.p, row, tc.want)
		}
	}
	if verOrder("v0.2.0-rc.10", "v0.2.0-rc.2") <= 0 ||
		verOrder("999999999999999999999999.0.0", "99999999999999999999999.0.0") <= 0 ||
		verOrder("1.0.0", "1.0.0-rc.1") <= 0 {
		t.Fatal("incorrect version ordering")
	}
}

func TestRegistryRejectsIncompleteResponses(t *testing.T) {
	registries(t, map[string]string{
		"ri/gh/rightkit-bad":                          `{"vers":"0.1.0"}`,
		"@rightkit%2fbad":                             `{"dist-tags":{"latest":"0.1.0"},"versions":{"0.2.0":{}}}`,
		"github.com/bogusyogi/rightkit/qa/go/@latest": `{"Version":"invalid"}`,
		"bogusyogi/rightkit.git/info/refs":            "not a Git advertisement",
	})
	for _, p := range []pin{
		{kind: "crate", name: "rightkit-bad"},
		{kind: "npm", name: "@rightkit/bad"},
		{kind: "go", name: "github.com/bogusyogi/rightkit/qa/go"},
		{kind: "tool", name: "github.com/bogusyogi/rightkit/tool", version: "abcdef123456"},
	} {
		if p.kind == "go" {
			old := goProxy
			goProxy = swiftHost
			t.Cleanup(func() { goProxy = old })
		}
		if got := askRegistry(context.Background(), p); strings.TrimSpace(got.why) == "" {
			t.Errorf("incomplete response accepted for %s", p.kind)
		}
	}
}

func TestPublicGoAndToolResponses(t *testing.T) {
	sha := "abcdef1234567890123456789012345678901234"
	registries(t, map[string]string{
		"github.com/bogusyogi/rightkit/qa/go/@latest":                        `{"Version":"v0.0.0-20261227061932-a41a08420852"}`,
		"github.com/bogusyogi/rightkit/right-stage/@latest":                  `{"Version":"v0.6.1"}`,
		"github.com/bogusyogi/rightkit/right-stage/@v/" + sha[:12] + ".info": `{"Version":"v0.6.1"}`,
		"github.com/bogusyogi/rightkit/right-stage/@v/012345abcdef.info":     `{"Version":"v0.6.0"}`,
	})
	old := goProxy
	goProxy = swiftHost
	t.Cleanup(func() { goProxy = old })
	for _, tc := range []struct {
		p    pin
		want string
	}{
		{pin{kind: "go", name: "github.com/bogusyogi/rightkit/qa/go", version: "v0.0.0-20261227061932-a41a08420852"}, "current"},
		{pin{kind: "tool", name: "github.com/bogusyogi/rightkit/right-stage", version: sha[:12]}, "current"},
		{pin{kind: "tool", name: "github.com/bogusyogi/rightkit/right-stage", version: "012345abcdef"}, "behind"},
		{pin{kind: "tool", name: "github.com/bogusyogi/rightkit/right-stage", version: "v0.6.0"}, "behind"},
		{pin{kind: "tool", name: "github.com/bogusyogi/rightkit/right-stage", version: "v0.6.1"}, "current"},
	} {
		got := askRegistry(context.Background(), tc.p)
		if got.why != "" || str(judgePin(tc.p, got), "status") != tc.want {
			t.Errorf("%s: %+v", tc.p.kind, got)
		}
	}
}

func TestPinRejectedSourcesDoNotEchoRemoteLocations(t *testing.T) {
	s := "https://example.invalid/untrusted.tgz?value=private"
	row := judgePin(pin{lock: "package.json", kind: "npm", name: "@rightkit/sdk", version: s, source: "unsupported npm declaration"}, published{})
	if row["status"] != "other-source" || strings.Contains(str(row, "locked"), "example.invalid") {
		t.Fatal("unsupported source leaked into the registry report")
	}
}
