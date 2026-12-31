package e2e_test

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"testing"
)

// The original release catalogue is frozen independently.
func TestDecemberGateWitnesses(t *testing.T) {
	raw, err := os.ReadFile("testdata/dec30/register.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		Cases []struct {
			ID, Observed, Expected string
			Sources                []string
		}
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open("testdata/dec30/failures.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 19 || len(reg.Cases) != 18 {
		t.Fatal("incomplete December register")
	}
	names := gateTestNames(t)
	seen := map[string]bool{}
	for _, row := range readFailureList(t) {
		seen[row[0]] = true
	}
	for i, c := range reg.Cases {
		row := rows[i+1]
		if len(row) != 6 || seen[c.ID] || row[0] != c.ID || row[1] != "gate" || row[2] != c.Observed || row[4] != c.Expected || len(c.Sources) != 2 || row[5] != c.Sources[1] || !names[row[5]] {
			t.Errorf("missing or changed witness for %s: %v", c.ID, row)
		}
		seen[c.ID] = true
	}
}

func TestSevenDayWitnesses(t *testing.T) {
	f, err := os.Open("testdata/dec30/seven-day.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil || len(rows) != 5 || len(rows[0]) != 6 {
		t.Fatalf("seven-day witness rows=%d err=%v", len(rows), err)
	}
	names := gateTestNames(t)
	seen := map[string]bool{}
	for i, id := range []string{"S01", "S02", "S03", "S04"} {
		row := rows[i+1]
		if row[0] != id || row[1] != "gate" || row[2] == "" || row[4] == "" || !names[row[5]] || seen[row[5]] {
			t.Errorf("missing or duplicate %s witness: %v", id, row)
		}
		seen[row[5]] = true
	}
}
