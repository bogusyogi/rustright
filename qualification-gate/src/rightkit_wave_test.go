package main

import "testing"

func TestRightKitLibraryWave(t *testing.T) {
	native := func(id string) *Workspace {
		return &Workspace{Kind: "cargo", ID: id, Dir: ".", Build: []Step{{Cmd: "cargo build -p " + id + " --locked --release"}}}
	}
	// A single jobserver may schedule more than four compatible packages.
	names := []string{"rightkit-signal", "rightkit-presence", "rightkit-vad", "rightkit-d", "rightkit-e"}
	for _, id := range names {
		if libraryName(native(id)) != id {
			t.Errorf("refused native recipe %q", id)
		}
	}
	if got := cohortChunks(names, 8000, "cargo build", " --locked --release"); len(got) != 1 || len(got[0]) != 5 {
		t.Fatalf("unnecessary split: %v", got)
	}
	for _, change := range []func(*Workspace){
		func(w *Workspace) { w.Build[0].Cmd += " --features desktop" },
		func(w *Workspace) { w.Build[0].Outputs = []string{"app"} },
		func(w *Workspace) { w.Setup = []Step{{Cmd: "prepare"}} },
		func(w *Workspace) { w.Package = []Step{{Cmd: "seal"}} },
		func(w *Workspace) { w.OnePass = true },
	} {
		w := native("rightkit-custom")
		change(w)
		if libraryName(w) != "" {
			t.Error("crossed a custom recipe")
		}
	}
}
