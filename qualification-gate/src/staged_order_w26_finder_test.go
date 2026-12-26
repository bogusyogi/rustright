package main

import (
	"slices"
	"testing"
)

func TestSelectedStagedProducerMovesAheadOfConsumerAcrossUnrelatedWork(t *testing.T) {
	plan := []string{"consumer", "unrelated", "producer"}
	want := []string{"producer", "consumer", "unrelated"}
	if got := stagedOrderFixture(t, plan, []string{"producer"}, plan); !slices.Equal(got, want) {
		t.Fatalf("out-of-order staging producer did not move ahead of the selected consumer: got %v, want %v", got, want)
	}
}

func TestSelectedStagedProducersKeepTheirOwnRelativeOrder(t *testing.T) {
	plan := []string{"before", "consumer", "unrelated", "producer-a", "producer-b", "last"}
	inputs := []string{"producer-b", "producer-a"}
	want := []string{"before", "producer-a", "producer-b", "consumer", "unrelated", "last"}
	if got := stagedOrderFixture(t, plan, inputs, plan); !slices.Equal(got, want) {
		t.Fatalf("dependency order should change only the moves needed to precede the consumer: got %v, want %v", got, want)
	}
}
