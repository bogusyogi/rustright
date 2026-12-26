package main

import (
	"testing"
)

// Third round of six (26 December 2026). A consumer takes its input's digest from the producer's stored sums only while the producer's own
// plan says it is a hit: a producer that will run (its list changed, say) has an old output, which the consumer must not take. Its input is
// then not made yet, and stageInputs refuses it with the existing "build the producer first" message, or the producer's job runs first
// when both are named (stages.go sorts a producer before its consumer).

// six3Fixture sets up a Gate home for the sums record of a producer step.
func six3Fixture(t *testing.T) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
}

// TestSix3A1ProducerThatRunsGivesNoSum (26 December 2026): the producer is planned to run, so the sum it stored last time is the old output's:
// the consumer's input is not made yet, and no digest is given.
func TestSix3A1ProducerThatRunsGivesNoSum(t *testing.T) {
	six3Fixture(t)
	step := planStep{Name: "build:1", Key: "six3prodkey0123456", Outputs: []string{"out.bin"}, Hit: false, Run: true}
	if err := writeJSON(sumsFile(step.Key), M{"out.bin": "oldsum:-rw"}); err != nil {
		t.Fatal(err)
	}
	sum, folder := producerSumA(step, "out.bin")
	if sum != "" || folder {
		t.Fatalf("a producer that runs gave its old output's sum %q (folder %v)", sum, folder)
	}
}

// TestSix3A2HitProducerGivesItsSum (26 December 2026): nothing changed, the producer is a hit, and the consumer takes the stored sum.
func TestSix3A2HitProducerGivesItsSum(t *testing.T) {
	six3Fixture(t)
	step := planStep{Name: "build:1", Key: "six3prodkey0123457", Outputs: []string{"out.bin"}, Hit: true}
	if err := writeJSON(sumsFile(step.Key), M{"out.bin": "goodsum:-rw"}); err != nil {
		t.Fatal(err)
	}
	if sum, folder := producerSumA(step, "out.bin"); sum != "goodsum" || folder {
		t.Fatalf("a producer that is a hit gave %q (folder %v), want goodsum", sum, folder)
	}
}

// TestSix3A3HitProducerWithoutSumIsAFolder (26 December 2026): a hit producer whose record has no sum for the output is a folder or a link,
// which an input is not, and that is refused.
func TestSix3A3HitProducerWithoutSumIsAFolder(t *testing.T) {
	six3Fixture(t)
	step := planStep{Name: "build:1", Key: "six3prodkey0123458", Outputs: []string{"out.bin"}, Hit: true}
	if err := writeJSON(sumsFile(step.Key), M{}); err != nil {
		t.Fatal(err)
	}
	if _, folder := producerSumA(step, "out.bin"); !folder {
		t.Fatal("a hit producer with no sum for its output was not named a folder")
	}
}
