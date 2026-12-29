package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestSwiftDeclarationsRefreshOnlyCanonicalExactPins(t *testing.T) {
	src := "// .package(url: \"https://github.com/bogusyogi/rightkit\", exact: \"0.1.0\")\r\n" +
		"let deps = [.package(\r\n  url: \"https://github.com/Orthic-Labs/rightkit.git\", // keep\r\n  exact: \"0.13.2\"),\r\n" +
		"  .package(url: \"https://github.com/other/another\", exact: \"0.2.0\"),\r\n" +
		"  .package(url: \"https://github.com/other/library\", exact: \"0.3.0\")]\r\n"
	file := "app/Package.swift"
	want := []pin{{lock: file, kind: "swift", name: "rightkit", version: "0.13.2", direct: true, source: "https://github.com/Orthic-Labs/rightkit"}}
	if got := swiftDeclarations(file, src); !reflect.DeepEqual(got, want) {
		t.Fatalf("declarations = %#v, want %#v", got, want)
	}
	got, err := refreshSwiftDeclarations(file, src, map[string]string{"rightkit": "0.16.0"})
	expected := strings.Replace(src, "exact: \"0.13.2\"", "exact: \"0.16.0\"", 1)
	if err != nil || got != expected {
		t.Fatalf("refresh = %q, %v; want %q", got, err, expected)
	}
}

func TestSwiftDeclarationsRefreshXcodeGen(t *testing.T) {
	src := "name: App\r\npackages:\r\n  RightKitSwift:\r\n    url: https://github.com/bogusyogi/rightkit # pinned\r\n    exactVersion: \"0.14.1\" # keep\r\n  Other:\r\n    url: https://github.com/other/other\r\n    exactVersion: \"0.3.0\"\r\ntargets: {}\r\n"
	file := "ios/project.yml"
	want := []pin{{lock: file, kind: "swift", name: "rightkit", version: "0.14.1", direct: true, source: "https://github.com/bogusyogi/rightkit"}}
	if got := swiftDeclarations(file, src); !reflect.DeepEqual(got, want) {
		t.Fatalf("declarations = %#v, want %#v", got, want)
	}
	got, err := refreshSwiftDeclarations(file, src, map[string]string{"rightkit": "0.16.0"})
	expected := strings.Replace(src, "\"0.14.1\"", "\"0.16.0\"", 1)
	if err != nil || got != expected {
		t.Fatalf("refresh = %q, %v; want %q", got, err, expected)
	}
}

func TestSwiftDeclarationsRejectUnpinnedOrUntrustedRightKit(t *testing.T) {
	for _, tc := range []struct{ file, src string }{
		{"Package.swift", `let d = [.package(url: "https://github.com/bogusyogi/rightkit", from: "0.14.1")]`},
		{"Package.swift", `let d = [.package(url: "https://github.com/bogusyogi/rightkit", revision: "123456")]`},
		{"Package.swift", `let d = [.package(url: "https://github.com/other/rightkit", exact: "0.14.1")]`},
		{"project.yaml", "packages:\n  RightKitSwift:\n    url: https://github.com/bogusyogi/rightkit\n    from: \"0.14.1\"\n"},
		{"project.yml", "packages:\n  RightKitSwift:\n    url: https://github.com/other/rightkit\n    exactVersion: \"0.14.1\"\n"},
	} {
		t.Run(tc.file+tc.src, func(t *testing.T) {
			pins := swiftDeclarations(tc.file, tc.src)
			if len(pins) != 1 || pins[0].source == "https://github.com/bogusyogi/rightkit" {
				t.Fatalf("untrusted or floating pin must be visible as unsupported: %#v", pins)
			}
			if _, err := refreshSwiftDeclarations(tc.file, tc.src, map[string]string{"rightkit": "0.16.0"}); err == nil {
				t.Fatal("unsupported pin must not be rewritten")
			}
		})
	}
}

func TestSwiftDeclarationsRejectInvalidReleaseAndLeaveUnrelatedFilesAlone(t *testing.T) {
	src := `.package(url: "https://github.com/bogusyogi/rightkit", exact: "0.14.1")`
	if _, err := refreshSwiftDeclarations("Package.swift", src, map[string]string{"rightkit": "latest"}); err == nil {
		t.Fatal("invalid release accepted")
	}
	got, err := refreshSwiftDeclarations("README.md", src, map[string]string{"rightkit": "0.16.0"})
	if err != nil || got != src || len(swiftDeclarations("README.md", src)) != 0 {
		t.Fatalf("unrelated file modified: %q, %v", got, err)
	}
}

func TestSwiftDeclarationsRejectExpressionsAndReadCommentedYAML(t *testing.T) {
	expr := `.package(url: "https://github.com/bogusyogi/rightkit", exact: "0.14.1" + suffix)`
	pins := swiftDeclarations("Package.swift", expr)
	if len(pins) != 1 {
		t.Fatalf("expression must be visible: %#v", pins)
	}
	if _, err := refreshSwiftDeclarations("Package.swift", expr, map[string]string{"rightkit": "0.16.0"}); err == nil {
		t.Fatal("expression must not be rewritten")
	}

	src := "packages: # pinned packages\r\n  RightKitSwift:\r\n    url: https://github.com/bogusyogi/rightkit\r\n    exactVersion: '0.14.1' # keep\r\n"
	if pins := swiftDeclarations("project.yml", src); len(pins) != 1 || pins[0].version != "0.14.1" {
		t.Fatalf("commented packages mapping was missed: %#v", pins)
	}
	got, err := refreshSwiftDeclarations("project.yml", src, map[string]string{"rightkit": "0.16.0"})
	want := strings.Replace(src, "0.14.1", "0.16.0", 1)
	if err != nil || got != want {
		t.Fatalf("refresh = %q, %v; want %q", got, err, want)
	}
}

func TestSwiftDeclarationsRefreshXcodeProjectMirror(t *testing.T) {
	src := `// !$*UTF8*$!
objects = {
  A1 /* XCRemoteSwiftPackageReference "rightkit" */ = {
    isa = XCRemoteSwiftPackageReference;
    repositoryURL = "https://github.com/Orthic-Labs/rightkit";
    requirement = {
      kind = exactVersion;
      version = 0.13.2;
    };
  };
  A2 /* other */ = {
    isa = XCRemoteSwiftPackageReference;
    repositoryURL = "https://github.com/other/library";
    requirement = { kind = exactVersion; version = 0.2.0; };
  };
};
`
	src = strings.ReplaceAll(src, "\n", "\r\n")
	file := "App.xcodeproj/project.pbxproj"
	want := []pin{{lock: file, kind: "swift", name: "rightkit", version: "0.13.2", direct: true, source: "https://github.com/Orthic-Labs/rightkit"}}
	if got := swiftDeclarations(file, src); !reflect.DeepEqual(got, want) {
		t.Fatalf("declarations = %#v, want %#v", got, want)
	}
	got, err := refreshSwiftDeclarations(file, src, map[string]string{"rightkit": "0.16.0"})
	if err != nil || got != strings.Replace(src, "version = 0.13.2", "version = 0.16.0", 1) {
		t.Fatalf("refresh = %q, %v", got, err)
	}
}

func TestSwiftDeclarationsRejectMalformedXcodeProjectAndDynamicSources(t *testing.T) {
	for _, tc := range []struct{ file, src string }{
		{"project.pbxproj", `A = { isa = XCRemoteSwiftPackageReference; repositoryURL = "https://github.com/bogusyogi/rightkit"; requirement = { kind = branch; branch = main; }; };`},
		{"project.pbxproj", `A = { isa = XCRemoteSwiftPackageReference; repositoryURL = "https://github.com/bogusyogi/rightkit"; requirement = { kind = exactVersion; version = 0.13.2; version = 0.12.0; }; };`},
		{"Package.swift", `let rightKitURL = "https://github.com/bogusyogi/rightkit"; let deps = [.package(url: rightKitURL, exact: "0.14.1")]`},
		{"project.yml", `packages: { RightKitSwift: { url: https://github.com/bogusyogi/rightkit, exactVersion: "0.14.1" } }`},
	} {
		t.Run(tc.file+tc.src, func(t *testing.T) {
			if pins := swiftDeclarations(tc.file, tc.src); len(pins) != 1 || pins[0].source == "https://github.com/bogusyogi/rightkit" {
				t.Fatalf("unsupported declaration must be visible: %#v", pins)
			}
			if _, err := refreshSwiftDeclarations(tc.file, tc.src, map[string]string{"rightkit": "0.16.0"}); err == nil {
				t.Fatal("unsupported declaration must not be rewritten")
			}
		})
	}
}
