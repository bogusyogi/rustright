package e2e_test

import (
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// L242: deletion used to go unnoticed. Require the exact frozen catalogue IDs and owners.
// Gate names are static references, not execution proof; release, rules and Legion
// references are external and unbound by this test.
func TestEveryFailureOnTheListHasItsTest(t *testing.T) {
	for _, problem := range documentedFailureListProblems(t, readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)) {
		t.Error(problem)
	}
}

func readFailureList(t *testing.T) [][]string {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "failures.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func gateTestNames(t *testing.T) map[string]bool {
	t.Helper()
	have := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range []string{".", "..", filepath.Join("..", "internal", "discover")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		parsed := map[string]*ast.File{}
		indexed := map[*ast.File]map[catalogueBoolScope]bool{}
		for _, platform := range cataloguePlatforms() {
			var sources []*ast.File
			scopes := map[string]catalogueBoolScope{}
			for _, name := range files {
				ok, err := platform.MatchFile(filepath.Dir(name), filepath.Base(name))
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					continue
				}
				file := parsed[name]
				if file == nil {
					file, err = parser.ParseFile(fset, name, nil, 0)
					if err != nil {
						t.Fatal(err)
					}
					parsed[name] = file
				}
				if strings.HasSuffix(name, "_test.go") {
					sources = append(sources, file)
				}
				scope := scopes[file.Name.Name]
				scope[0] = scope[0] || file.Scope.Lookup("true") != nil
				scope[1] = scope[1] || file.Scope.Lookup("false") != nil
				scopes[file.Name.Name] = scope
			}
			for _, file := range sources {
				scope := scopes[file.Name.Name]
				if indexed[file] == nil {
					indexed[file] = map[catalogueBoolScope]bool{}
				}
				if !indexed[file][scope] {
					indexCatalogueFile(file, scope, have)
					indexed[file][scope] = true
				}
			}
		}
	}
	return have
}

type catalogueBoolScope [2]bool

func (s catalogueBoolScope) shadows(word string) bool {
	return word == "true" && s[0] || word == "false" && s[1]
}

func indexCatalogueFile(file *ast.File, scope catalogueBoolScope, have map[string]bool) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !catalogueUnitTest(file, fn) {
			continue
		}
		have[fn.Name.Name] = true
		var visit func(ast.Node) bool
		visit = func(n ast.Node) bool {
			// Only registrations in the test body count. A nested function
			// could be a callback or an unused helper, so we do not index it.
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if block, ok := n.(*ast.BlockStmt); ok {
				reachable := true
				for _, statement := range block.List {
					if _, labelled := statement.(*ast.LabeledStmt); labelled {
						reachable = true // a jump might reach this label
					}
					if reachable {
						ast.Inspect(statement, visit)
					}
					if _, returned := statement.(*ast.ReturnStmt); returned {
						reachable = false
					}
				}
				return false
			}
			if loop, ok := n.(*ast.ForStmt); ok {
				// The initializer runs, but literal false prevents both the body and post.
				if cond, ok := ast.Unparen(loop.Cond).(*ast.Ident); ok &&
					cond.Name == "false" && cond.Obj == nil && !scope.shadows(cond.Name) {
					if loop.Init != nil {
						ast.Inspect(loop.Init, visit)
					}
					return false
				}
			}
			if branch, ok := n.(*ast.IfStmt); ok {
				// Only prune an unshadowed, predeclared literal. Arbitrary
				// conditions and runtime reachability are outside this guard.
				if cond, ok := ast.Unparen(branch.Cond).(*ast.Ident); ok && cond.Obj == nil && !scope.shadows(cond.Name) {
					if cond.Name == "true" || cond.Name == "false" {
						if branch.Init != nil {
							ast.Inspect(branch.Init, visit)
						}
						if cond.Name == "true" {
							ast.Inspect(branch.Body, visit)
						} else if branch.Else != nil {
							ast.Inspect(branch.Else, visit)
						}
						return false
					}
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "step" {
				return true
			}
			receiver, ok := method.X.(*ast.Ident)
			if !ok || !catalogueJourneyReceiver(receiver) {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			if step, err := strconv.Unquote(literal.Value); err == nil {
				have[fn.Name.Name+" > "+step] = true
			}
			return true
		}
		ast.Inspect(fn.Body, visit)
	}
}

// A journey step is a call on the locally bound result of newJourney, not
// just any method named step on an identifier with the same spelling.
func catalogueJourneyReceiver(receiver *ast.Ident) bool {
	if receiver.Name != "j" || receiver.Obj == nil {
		return false
	}
	binding, ok := receiver.Obj.Decl.(*ast.AssignStmt)
	if !ok || binding.Tok != token.DEFINE || len(binding.Lhs) != 1 || len(binding.Rhs) != 1 {
		return false
	}
	call, ok := ast.Unparen(binding.Rhs[0]).(*ast.CallExpr)
	if !ok {
		return false
	}
	constructor, ok := call.Fun.(*ast.Ident)
	// Cross-file declarations are left unresolved by the per-file parser.
	// A resolved non-function binding instead shadows the package constructor.
	return ok && constructor.Name == "newJourney" && (constructor.Obj == nil || constructor.Obj.Kind == ast.Fun)
}

// Resolve declarations only among files that build together on a target.
// The final name map is the union of separately evaluated targets.
func cataloguePlatforms() []build.Context {
	var platforms []build.Context
	ctx := build.Default
	ctx.CgoEnabled = false
	for _, os := range []string{"darwin", "linux", "windows"} {
		ctx.GOOS = os
		for _, arch := range []string{"amd64", "arm64"} {
			ctx.GOARCH = arch
			if os == "windows" && arch == "arm64" {
				continue // Dell and hosted Windows use amd64.
			}
			platforms = append(platforms, ctx)
		}
	}
	return platforms
}

// Match Go's test naming and the ordinary imported *testing.T signature. This
// is source discovery only; it does not type-check or execute the test body.
func catalogueUnitTest(file *ast.File, fn *ast.FuncDecl) bool {
	suffix, ok := strings.CutPrefix(fn.Name.Name, "Test")
	r, _ := utf8.DecodeRuneInString(suffix)
	if !ok || unicode.IsLower(r) || fn.Recv != nil || fn.Body == nil || fn.Type.TypeParams != nil ||
		fn.Type.Results.NumFields() != 0 || fn.Type.Params.NumFields() != 1 {
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := ptr.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "testing" {
			continue
		}
		if imp.Name == nil && pkg.Name == "testing" || imp.Name != nil && pkg.Name == imp.Name.Name {
			return true
		}
	}
	return false
}

// Seal each append-only cohort independently: deleting an ID from both files cannot
// quietly shrink the denominator. See testdata/FAILURE-CATALOGUE.md.
var failureBindingPins = []struct {
	count  int
	digest string
}{
	{440, "8f896fdb9b8d348d99149a0973ee177457710ea9943ad6e05aa3cfc3ce631e3c"},
	{1, "83a9bb0544a57fa23c30622e43e815b5de05c1e9717f09fba9221e588cb1d7a0"},
	{11, "b9410172d884b3cc830c3c8447d199f03129944d35f7cc90e023bf81cfc9c585"},
	{3, "e22e3eb613b540793422b3ee0ffa3ad19ca71b668d79766cb5643bdf12130600"},
	{1, "5dd4ab682baf0519b5a54b9794870416cc6613729daafc2a7352da9905604577"},
	{1, "df18534730f55967fd2677aea5cc27e7c7c1c5cebf1526070b5dce89aa69e8a4"},
	{1, "d9ff0f870097dc5f7a1a008e7098660606a82f3cd81e5d1e370d71cd985e75e1"},
	{2, "c7a460bdab27c1ba3ebeb572c22b4251601fd894f38270154e6844e0219a410c"},
	{1, "731802f6cde1608bb21df72bee4035478eb8023182da0f45ccf2fe8102558a70"},
	{1, "3afe34c1524d03a2d1ab1780d2527575748f03f834235695bd8b7c6f00c3d004"},
	{1, "90cbaff1f1a0ef9f5671a4b454dbf4602d51675cb08b64e70c5d778d7f08bc52"},
	{1, "68164cb4ab42e7115a70c1f3cc49cff80ac9002511e9d31329d570217c3b001e"},
	{1, "b800d8144415f913eedae545539433fe441f65e1ced95f49c54c409d6535ce14"},
}

func checkFailureBindingPins(ids []string) error {
	offset := 0
	seen := make(map[string]bool, len(ids))
	for _, pin := range failureBindingPins {
		end := offset + pin.count
		if end > len(ids) {
			return fmt.Errorf("required failure roster missing bindings in cohort starting at row %d", offset+1)
		}
		cohort := ids[offset:end]
		digest := sha256.Sum256([]byte(strings.Join(cohort, "\n") + "\n"))
		if fmt.Sprintf("%x", digest) != pin.digest {
			return fmt.Errorf("required failure roster changed in cohort starting at row %d", offset+1)
		}
		for _, binding := range cohort {
			id, owner, ok := strings.Cut(binding, ":")
			if !ok || id == "" || (owner != "gate" && owner != "release" && owner != "rules" && owner != "legion") {
				return fmt.Errorf("required failure roster has invalid binding %q", binding)
			}
			if seen[id] {
				return fmt.Errorf("required failure roster has duplicate ID %s", id)
			}
			seen[id] = true
		}
		offset = end
	}
	if len(ids) != offset {
		return fmt.Errorf("required failure roster has %d unpinned bindings", len(ids)-offset)
	}
	return nil
}

func readRequiredFailureBindings(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "required-failure-bindings.txt"))
	if err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(string(data))
	if err := checkFailureBindingPins(ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func failureListProblems(rows [][]string, required []string, have map[string]bool) []string {
	header := []string{"id", "owner", "failure", "reported", "what must hold", "tests"}
	if len(rows) == 0 || !slices.Equal(rows[0], header) {
		return []string{"failure catalogue header does not match its schema"}
	}
	var problems []string
	want, seen := map[string]string{}, map[string]bool{}
	for _, binding := range required {
		id, owner, _ := strings.Cut(binding, ":")
		want[id] = owner
	}
	for _, row := range rows[1:] {
		if len(row) != len(header) {
			problems = append(problems, fmt.Sprintf("failure catalogue row has %d columns, want %d", len(row), len(header)))
			continue
		}
		id, owner, tests := row[0], row[1], strings.Split(row[5], "; ")
		if id == "" || seen[id] {
			problems = append(problems, fmt.Sprintf("failure %q is listed twice or has no id", id))
		}
		seen[id] = true
		if pinnedOwner, ok := want[id]; !ok {
			problems = append(problems, fmt.Sprintf("unexpected failure %s", id))
		} else if owner != pinnedOwner {
			problems = append(problems, fmt.Sprintf("failure %s has owner %q, want frozen owner %q", id, owner, pinnedOwner))
		}
		switch owner {
		case "gate", "release", "rules", "legion":
		default:
			problems = append(problems, fmt.Sprintf("failure %s has unknown owner %q", id, owner))
		}
		for _, name := range tests {
			if strings.TrimSpace(name) == "" || owner == "gate" && !have[name] {
				problems = append(problems, fmt.Sprintf("failure %s (%s) has no test reference: %q", id, row[2], name))
			}
		}
	}
	for _, binding := range required {
		id, _, _ := strings.Cut(binding, ":")
		if !seen[id] {
			problems = append(problems, fmt.Sprintf("missing required failure %s", id))
		}
	}
	return problems
}

func TestFailureRosterRefusesItsOwnDeletionOrSubstitution(t *testing.T) {
	ids := readRequiredFailureBindings(t)
	if err := checkFailureBindingPins(ids[1:]); err == nil {
		t.Fatal("required roster accepted deletion")
	}
	replaced := append([]string(nil), ids...)
	id, owner, _ := strings.Cut(ids[0], ":")
	replaced[0] = "L999999:" + owner
	if err := checkFailureBindingPins(replaced); err == nil {
		t.Fatal("required roster accepted equal-size substitution")
	}
	replaced[0] = id + ":" + either(owner == "gate", "release", "gate")
	if err := checkFailureBindingPins(replaced); err == nil {
		t.Fatal("required roster accepted owner-only substitution")
	}
}

func TestFailureListRefusesMissingOrReplacedID(t *testing.T) {
	rows, required, have := readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		t.Fatalf("unchanged catalogue rejected: %v", problems)
	}

	const missingID, fakeID = "L242", "L999999"
	for _, row := range rows[1:] {
		if row[0] == fakeID {
			t.Fatalf("mutation ID %s already exists", fakeID)
		}
	}
	for i, row := range rows[1:] {
		if row[0] != missingID {
			continue
		}
		t.Run("remove required ID above legacy minimum", func(t *testing.T) {
			mutated := append(append([][]string(nil), rows[:i+1]...), rows[i+2:]...)
			if problems := strings.Join(failureListProblems(mutated, required, have), "\n"); !strings.Contains(problems, "missing required failure L242") {
				t.Fatalf("required deletion was not rejected: %q", problems)
			}
		})
		t.Run("replace required ID without changing count or witness", func(t *testing.T) {
			mutated := append([][]string(nil), rows...)
			mutated[i+1] = append([]string(nil), row...)
			mutated[i+1][0] = fakeID
			problems := strings.Join(failureListProblems(mutated, required, have), "\n")
			if !strings.Contains(problems, "missing required failure L242") || !strings.Contains(problems, "unexpected failure L999999") {
				t.Fatalf("same-size substitution was not rejected: %q", problems)
			}
		})
		return
	}
	t.Fatalf("mutation seed %s is absent from catalogue", missingID)
}

func TestFailureListRefusesOwnerReassignment(t *testing.T) {
	rows, required, have := readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		t.Fatalf("unchanged catalogue rejected: %v", problems)
	}
	for i, row := range rows[1:] {
		if row[0] != "L242" {
			continue
		}
		if row[1] != "gate" {
			t.Fatal("L242 is not bound to Gate")
		}
		mutated := append([][]string(nil), rows...)
		mutated[i+1] = append([]string(nil), row...)
		mutated[i+1][1], mutated[i+1][5] = "release", "NonexistentReleaseTest"
		problems := strings.Join(failureListProblems(mutated, required, have), "\n")
		if !strings.Contains(problems, `failure L242 has owner "release", want frozen owner "gate"`) {
			t.Fatalf("owner reassignment without changing IDs was not refused: %q", problems)
		}
		return
	}
	t.Fatal("mutation seed L242 is absent from catalogue")
}

// Two programs of a crate fail and a third passes with many tests: the screen names both, and shows why.
func TestJourneyFailedTestProgramsAreNamed(t *testing.T) {
	j := newJourney(t)
	standardApp(j.envBox, "Cargo.toml", "Cargo.lock", "src", "tests")
	j.write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"std_app\"\nversion = \"0.1.0\"\n")
	loud := ""
	for i := range 40 {
		loud += fmt.Sprintf("#[test]\nfn fine_%d() {}\n", i)
	}
	j.write("tests/a_first.rs", "#[test]\nfn sells() {\n    panic!(\"the shop is shut\");\n}\n")
	j.write("tests/b_second.rs", "#[test]\nfn quits() {\n    std::process::exit(7);\n}\n")
	j.write("tests/c_loud.rs", loud)
	j.commit("two failures and a loud pass")
	said := j.say(1, "build", "--workspace", "app")
	for _, want := range []string{"gate: FAILED ", "a_first", "the shop is shut", "b_second", either(runtime.GOOS == "windows", "exit status 0x00000007", "exit status 7")} {
		if !strings.Contains(said, want) {
			t.Errorf("a failed test step does not say %q:\n%s", want, said)
		}
	}
	if strings.Count(said, "gate: FAILED ") != 2 {
		t.Errorf("not the two that failed:\n%s", said)
	}
}
