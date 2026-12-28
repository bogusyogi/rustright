package main

import "testing"

func TestRightKitLibraryWave(t *testing.T) {
	native := func(id string) *Workspace {
		return &Workspace{Kind: "cargo", ID: id, Dir: ".", Build: []Step{{Cmd: "cargo build -p " + id + " --locked --release"}}}
	}
	a, b, c := native("rightkit-signal"), native("rightkit-presence"), native("rightkit-vad")
	for _, tc := range []struct {
		parts        []*Workspace
		budget, want int
	}{
		{[]*Workspace{a, b, c}, 4, 3}, {[]*Workspace{a, b, c}, 2, 2}, {[]*Workspace{a, b, c}, 1, 1},
		{[]*Workspace{a, b, a}, 4, 2}, {[]*Workspace{a, native("desktop"), b}, 4, 1},
		{[]*Workspace{a, b, c, native("rightkit-d"), native("rightkit-e")}, 12, 4},
	} {
		if got := libraryWidth(tc.parts, tc.budget); got != tc.want {
			t.Errorf("got width %d, want %d", got, tc.want)
		}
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
		if libraryWidth([]*Workspace{a, w, b}, 4) != 1 {
			t.Error("crossed a custom recipe")
		}
	}
}
