package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// This is source traceability only. A referenced test is not automatically
// equivalent to its whole requirement, and its presence is not a passing run.
// Behavioral results remain in the selected manifest and the retained native,
// legacy, provider and publication proofs described by ACCEPTANCE-MAP.json.
type acceptanceAnchor struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Symbol     string `json:"symbol"`
	Journey    string `json:"journey"`
	Lane       string `json:"lane"`
}

type acceptanceGroup struct {
	ID           string             `json:"id"`
	Observations []string           `json:"observations"`
	Additional   []acceptanceAnchor `json:"additional_assertions"`
	Remaining    string             `json:"remaining"`
}

type acceptanceObservation struct {
	ID       string             `json:"id"`
	Decision string             `json:"decision"`
	Groups   []string           `json:"groups"`
	Anchors  []acceptanceAnchor `json:"anchors"`
	Proof    string             `json:"runtime_proof"`
}

type acceptanceMap struct {
	Schema    string `json:"schema"`
	Canonical struct {
		Design       string `json:"design"`
		DesignSHA256 string `json:"design_sha256"`
	} `json:"canonical"`
	Groups       []acceptanceGroup       `json:"groups"`
	Observations []acceptanceObservation `json:"observations"`
}

func checkAcceptanceMap(repo, kit string, m manifest) (string, error) {
	raw, err := os.ReadFile(filepath.Join(kit, "ACCEPTANCE-MAP.json"))
	if err != nil {
		return "", err
	}
	var source acceptanceMap
	if err = json.Unmarshal(raw, &source); err != nil {
		return "", err
	}
	if source.Schema != "rustright.acceptance-map/1" || len(source.Groups) != 53 || len(source.Observations) != 215 {
		return "", fmt.Errorf("acceptance map must retain all 53 design groups and 215 historical IDs")
	}
	groups := map[string]acceptanceGroup{}
	for _, group := range source.Groups {
		if _, duplicate := groups[group.ID]; duplicate || group.Remaining == "" {
			return "", fmt.Errorf("duplicate or unscoped acceptance group %q", group.ID)
		}
		groups[group.ID] = group
	}
	for letter, count := range map[string]int{"A": 8, "B": 7, "C": 7, "D": 8, "E": 5, "F": 4, "G": 3, "H": 5, "I": 4, "J": 2} {
		for n := 1; n <= count; n++ {
			if _, ok := groups[fmt.Sprintf("%s%02d", letter, n)]; !ok {
				return "", fmt.Errorf("missing acceptance group %s%02d", letter, n)
			}
		}
	}
	observations := map[string]acceptanceObservation{}
	for _, observation := range source.Observations {
		if _, duplicate := observations[observation.ID]; duplicate || len(observation.Groups) == 0 {
			return "", fmt.Errorf("duplicate or ungrouped observation %q", observation.ID)
		}
		want := "exact_candidate_execution_required"
		switch observation.Decision {
		case "Outside":
			want = "outside_runtime_scope"
		case "Unresolved":
			want = "observation_required_without_causal_verdict"
		case "Active", "Revised":
		default:
			return "", fmt.Errorf("unknown disposition for %s: %s", observation.ID, observation.Decision)
		}
		if observation.Proof != want {
			return "", fmt.Errorf("%s changes the scope of its historical disposition", observation.ID)
		}
		observations[observation.ID] = observation
		seen := map[string]bool{}
		for _, id := range observation.Groups {
			group, ok := groups[id]
			if !ok || seen[id] || !hasString(group.Observations, observation.ID) {
				return "", fmt.Errorf("inconsistent acceptance mapping %s -> %s", observation.ID, id)
			}
			seen[id] = true
		}
	}
	for n := 0; n < 215; n++ {
		if _, ok := observations[fmt.Sprintf("L%d", n)]; !ok {
			return "", fmt.Errorf("acceptance map omits L%d", n)
		}
	}
	journeys := map[string]string{}
	for _, journey := range m.Journeys {
		journeys[journey.Name] = journey.Lane
	}
	anchors := []acceptanceAnchor{}
	for _, group := range source.Groups {
		seen := map[string]bool{}
		for _, id := range group.Observations {
			observation, ok := observations[id]
			if !ok || seen[id] || !hasString(observation.Groups, group.ID) {
				return "", fmt.Errorf("inconsistent acceptance mapping %s -> %s", group.ID, id)
			}
			seen[id] = true
		}
		for _, anchor := range group.Additional {
			if journeys[anchor.Journey] == "" || journeys[anchor.Journey] != anchor.Lane {
				return "", fmt.Errorf("%s refers to an undeclared journey/lane: %s/%s", group.ID, anchor.Journey, anchor.Lane)
			}
			anchors = append(anchors, anchor)
		}
	}
	for _, observation := range source.Observations {
		anchors = append(anchors, observation.Anchors...)
	}
	rightkit := os.Getenv("RR_RIGHTKIT_SOURCE_ROOT")
	if rightkit != "" {
		path := filepath.Join(rightkit, filepath.FromSlash(source.Canonical.Design))
		if !isWithin(rightkit, path) {
			return "", fmt.Errorf("canonical design path leaves the RightKit source root")
		}
		design, err := os.ReadFile(path)
		if err != nil || digest(design) != source.Canonical.DesignSHA256 {
			return "", fmt.Errorf("acceptance map differs from the canonical attached design: %v", err)
		}
	}
	checked := map[string]bool{}
	for _, anchor := range anchors {
		root := repo
		if anchor.Repository == "rightkit" {
			if rightkit == "" {
				continue // The owning RightKit preflight checks these source links.
			}
			root = rightkit
		} else if anchor.Repository != "rustright" {
			return "", fmt.Errorf("unknown assertion repository %q", anchor.Repository)
		}
		key := anchor.Repository + ":" + anchor.Path + ":" + anchor.Symbol
		if checked[key] {
			continue
		}
		checked[key] = true
		path := filepath.Join(root, filepath.FromSlash(anchor.Path))
		if anchor.Symbol == "" || !isWithin(root, path) {
			return "", fmt.Errorf("invalid acceptance anchor %s", key)
		}
		if strings.HasSuffix(path, ".go") {
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return "", err
			}
			found := false
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == anchor.Symbol {
					found = true
				}
			}
			if !found {
				return "", fmt.Errorf("acceptance anchor has no actual Go declaration: %s", key)
			}
		} else {
			content, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(content), anchor.Symbol) {
				return "", fmt.Errorf("acceptance source anchor is missing: %s (%v)", key, err)
			}
		}
	}
	return digest(raw), nil
}

func hasString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
