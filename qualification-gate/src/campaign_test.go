package main

import (
	"fmt"
	"slices"
	"testing"
)

func TestStage0CampaignCoverageAndResume(t *testing.T) {
	for _, size := range []int{39, 94} {
		var ids, asked []string
		costs := map[string]float64{}
		for i := range size {
			id := fmt.Sprintf("pkg-%02d", i)
			ids = append(ids, id)
			costs[id] = 20
		}
		done := map[string]bool{ids[1]: true}
		pending := func(group []string) []string {
			return slices.DeleteFunc(slices.Clone(group), func(id string) bool { return done[id] })
		}
		want := pending(ids)
		calls := 0
		code := runCampaign(ids, costs, func() bool { return true }, pending, func(group []string) int {
			if calls == 0 && len(group) <= 14 {
				t.Fatal("arbitrary cutoff")
			}
			calls++
			for _, id := range group {
				if done[id] {
					t.Fatalf("repeated %s", id)
				}
				done[id] = true
				asked = append(asked, id)
			}
			return exitOK
		})
		if code != exitOK || calls < 2 || !slices.Equal(asked, want) {
			t.Fatalf("campaign %d: %v %d", size, asked, code)
		}
	}
}

func TestStage0CampaignStops(t *testing.T) {
	ids := []string{"a", "b", "c"}
	for _, mode := range []string{"failure", "no progress", "changed", "lost receipt"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			check := func() bool { return mode != "changed" || calls == 0 }
			pending := func(group []string) []string {
				if calls == 0 || mode == "no progress" || mode == "lost receipt" && len(group) == 3 {
					return group
				}
				return nil
			}
			code := runCampaign(ids, map[string]float64{"a": 712}, check, pending, func(group []string) int {
				calls++
				if mode == "failure" {
					return exitUsage
				}
				return exitOK
			})
			if code == exitOK || calls != either(mode == "lost receipt", 2, 1) || (mode == "failure" && code != exitUsage) {
				t.Fatalf("status %d, %d requests", code, calls)
			}
		})
	}
}

func TestStage0CampaignEvidence(t *testing.T) {
	a := M{"build_status": "pass", "tests_status": "pass", "class_a": "pass", "status": "pass"}
	d := M{"commit": "c", "tree": "t", "build_digest": "b", "test_digest": "v", "workspaces": M{"a": a}}
	ids := []string{"a", "b"}
	if got := campaignPending(ids, "c", "t", d); !slices.Equal(got, []string{"b"}) {
		t.Fatal(got)
	}
	for _, field := range []string{"tree", "commit", "test_digest", "build_digest"} {
		old := d[field]
		d[field] = ""
		if len(campaignPending(ids, "c", "t", d)) != 2 {
			t.Fatal(field)
		}
		d[field] = old
	}
	if cost := campaignCosts("rk", "c", []byte("{\"repo\":\"rk\",\"test_binary_seconds\":{\"a/integration\":712}}\n{\"repo\":\"other\",\"crate_seconds\":{\"a\":890}}"))["a"]; cost != 712 {
		t.Fatal(cost)
	}
}

func TestStage0CampaignForecast(t *testing.T) {
	raw := []byte(`{"repo":"rk","crate_seconds":{"a":41},"test_binary_seconds":{"a/unit":25,"a/integration":35},"test_seconds":{"a cargo test":75}}
{"repo":"rk","crate_seconds":{"a":5},"test_binary_seconds":{"a/one":60}}
{"repo":"rk","crate_seconds":{"b":11},"test_binary_seconds":{"b/one":12,"b/two":13}}`)
	costs := campaignCosts("rk", "c", raw)
	if costs["a"] != 116 || costs["b"] != 36 {
		t.Fatal(costs)
	}
}

func TestStage0CampaignCapHistory(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	raw := []byte(`{"repo":"rk","commit":"c","status":"fail","worked_seconds":590,"workspaces":"a b c d e"}`)
	if len(campaignGroups(ids, campaignCosts("rk", "other", raw))) != 1 {
		t.Fatal("different revision forced a split")
	}
	for _, group := range campaignGroups(ids, campaignCosts("rk", "c", raw)) {
		if len(group) > 2 {
			t.Fatal("repeated an exhausted group", group)
		}
	}
}

func TestCampaignPartialTimingsKeepPlanningReserve(t *testing.T) {
	// The Dell packed 18 packages together. Most had only fractional test
	// timings in the ledger's slowest-ten samples, with no compile sample.
	ids := []string{"server", "contract"}
	ledger := `{"repo":"rk","test_seconds":{"server cargo test":336},"crate_seconds":{"contract":68.9}}` + "\n"
	for i := range 16 {
		id := fmt.Sprintf("member-%02d", i)
		ids = append(ids, id)
		ledger += fmt.Sprintf(`{"repo":"rk","test_seconds":{"%s cargo test":0.1}}`+"\n", id)
	}
	groups := campaignGroups(ids, campaignCosts("rk", "c", []byte(ledger)))
	if len(groups[0]) > 2 {
		t.Fatalf("short test hid missing compile history: %v", groups)
	}
	var got []string
	for _, group := range groups {
		if len(group) > 5 {
			t.Fatalf("incomplete samples displaced the fallback: %v", group)
		}
		got = append(got, group...)
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("membership changed: %v", got)
	}
}
