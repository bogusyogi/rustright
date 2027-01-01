package discover

import (
	"slices"
	"testing"
)

func TestPrivateDesktopProgramOutputs(t *testing.T) {
	files, read := repo(kv("Cargo.toml", "[workspace]\nmembers=[\"ui\",\"ui/dev\"]\n", "Cargo.lock", "",
		"ui/Cargo.toml", "[package]\nname=\"shell\"\n", "ui/tauri.conf.json", "{}", "ui/src/main.rs", "",
		"ui/dev/Cargo.toml", "[package]\nname=\"example-dev\"\npublish=false\n[[bin]]\nname=\"example-dev\"\npath=\"src/main.rs\"\n[[bin]]\nname=\"example-dev-core\"\npath=\"src/core.rs\"\n[dependencies]\nshell={path=\"..\"}\nrightkit-qa-host=\"1\"\n",
		"ui/dev/src/main.rs", "", "ui/dev/src/core.rs", ""))
	f := finder{files: files, read: read}
	app, bins, err := f.desktopEntry("ui/dev")
	if err != nil || app != "ui" || !slices.Equal(bins, []string{"release/example-dev{exe}", "release/example-dev-core{exe}"}) {
		t.Fatal(app, bins, err)
	}
}

func TestDesktopDiscoveryWithoutOverrides(t *testing.T) {
	files := kv("Cargo.toml", "[workspace]\nmembers=[\"ui\",\"ui/dev\"]\n", "Cargo.lock", "",
		"ui/Cargo.toml", "[package]\nname=\"shell\"\n", "ui/tauri.conf.json", "{}", "ui/src/lib.rs", "",
		"ui/dev/Cargo.toml", "[package]\nname=\"example-dev\"\npublish=false\n[dependencies]\nshell={path=\"..\"}\nrightkit-qa-host=\"1\"\n",
		"ui/dev/src/main.rs", "")
	doc, _, _ := run(t, files)
	app, dev := workspace(t, doc, "shell"), workspace(t, doc, "example-dev")
	if app["dev_entry"] != "example-dev" || dev["private_desktop"] != true {
		t.Fatal(app, dev)
	}
	steps := dev["build"].([]any)
	if len(steps) != 2 {
		t.Fatal(steps)
	}
	for _, raw := range steps {
		if !slices.Equal(strs(raw.(map[string]any)["outputs"]), []string{"release/example-dev{exe}"}) {
			t.Fatal(raw)
		}
	}
}
