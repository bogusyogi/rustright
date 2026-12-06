#!/bin/sh
# Scratch only, never on the qualification branch. On Windows: break each of the
# Windows-specific fixes in a copy of the source and expect its test to fail.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)/qualification-gate
WORK=$(mktemp -d)
bad=0
export GOFLAGS=-buildvcs=false
prep() { rm -rf "$WORK/src" && cp -r "$ROOT/src" "$WORK/src"; }
edit() { sed -i.bak "$2" "$WORK/src/$1" && rm -f "$WORK/src/$1.bak"; if cmp -s "$WORK/src/$1" "$ROOT/src/$1"; then echo "NOT APPLIED to $1: $2"; bad=1; fi; }
unit() { # name, go test -run pattern
  if (cd "$WORK/src" && go test -count=1 -run "$2" . >"$WORK/test.log" 2>&1); then echo "NOT CAUGHT   $1"; bad=1; cat "$WORK/test.log"
  else echo "caught       $1"; grep -E -- "--- FAIL|_test.go:[0-9]+:|^# |cannot|undefined" "$WORK/test.log" | head -6; fi
}
accept() { # name, expectation (fail|pass), tests
  (cd "$WORK/src" && go build -o "$WORK/gate-$1.exe" .) || { echo "NO BUILD     $1"; bad=1; return; }
  (cd "$ROOT" && GATE_BIN="$WORK/gate-$1.exe" python3 acceptance/test_fixes.py $3 >"$WORK/test.log" 2>&1); code=$?
  if [ "$2" = fail ] && [ $code = 0 ]; then echo "NOT CAUGHT   $1"; bad=1
  elif [ "$2" = pass ] && [ $code != 0 ]; then echo "UNEXPECTED FAILURE $1"; bad=1; tail -30 "$WORK/test.log"
  else echo "as expected ($2)  $1"; grep -E "^(FAIL|AssertionError|OK|Ran)" "$WORK/test.log" | cut -c1-400 | head -6; fi
}
NORETRY='s/func remove(path string) bool { return settled(func() error { return os.Remove(path) }) == nil }/func remove(path string) bool { return os.Remove(path) == nil }/'
NOSETTLE='s/if exists(resultPath) || exists(testingPath(jobID)) {/if exists(resultPath) {/'
HELD=AStateFileThatCouldNotBeRemoved.test_a_state_file_someone_has_open_is_not_a_dead_runner

prep; edit util.go "$NORETRY"; unit remove-not-retried TestAFileSomeoneIsReadingIsStillRemoved
prep; edit proc_windows.go 's/c.Err = errors.New("the gate has no Job Object to own this command.s process tree")/_ = errors.New/'; unit started-without-a-job-object TestWithNoJobObjectNothingIsStartedAndJobsAreRefused
prep; edit broker.go 's/if !ownsTrees() {/if false \&\& !ownsTrees() {/'; unit jobs-not-refused-without-a-job-object TestWithNoJobObjectNothingIsStartedAndJobsAreRefused
prep; edit proc_windows.go 's/^	_ = k.Run()$/	_ = k/'; unit unowned-command-left-running TestACommandThatCannotBePutInItsJobIsEndedAtOnce
prep; edit util.go 's/if last := lastStamp.Load(); stamp <= last {/if last := lastStamp.Load(); false \&\& stamp <= last {/'; unit ids-made-in-one-clock-tick TestIdsSortInTheOrderTheyWereMade
prep; edit util.go 's/if settled(func() (err error) { b, err = readFile(path); return }) != nil {/var err error; if b, err = readFile(path); err != nil {/'; unit read-not-tried-again TestAFileBeingReplacedIsStillRead
prep; if (cd "$WORK/src" && go test -count=1 -run TestAFileBeingReplacedIsStillRead . >"$WORK/test.log" 2>&1); then echo "passes unbroken   TestAFileBeingReplacedIsStillRead"; else echo "FAILS UNBROKEN TestAFileBeingReplacedIsStillRead"; bad=1; cat "$WORK/test.log"; fi
prep; edit util.go "$NORETRY"; edit broker.go "$NOSETTLE"; accept held-file-read-as-dead-runner fail $HELD
prep; edit broker.go "$NOSETTLE"; accept held-longer-than-the-retry-without-the-settle-rule fail $HELD
prep; edit util.go "$NORETRY"; accept settle-rule-alone pass $HELD
prep; accept unbroken pass $HELD
[ "$bad" = 0 ] && echo "every Windows fix is held by its test" || { echo "PROBLEM: see above"; exit 1; }
