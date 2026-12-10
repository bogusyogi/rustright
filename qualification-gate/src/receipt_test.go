package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/hex"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }

// Every signature in the previous broker's vector file was made by its Rust
// code. They verify here only if the Go canonical bytes are the same bytes.
func TestTheOldSignedVectorsVerifyUnderTheseCanonicalBytes(t *testing.T) {
	raw, err := os.ReadFile("testdata/receipt-vectors.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	doc := parseJSON(raw)
	pin := doc["pins"].(M)
	if key := keyFromSecret(mustHex(strings.Repeat("07", 32))); key.id != pin["keyId"] || hex.EncodeToString(key.public()) != pin["publicKey"] {
		t.Fatalf("the vector key is not derived the same way: %s", key.id)
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), mustHex(str(pin, "publicKey")))
	good := 0
	for _, c := range doc["cases"].([]any) {
		envelope := c.(M)["receipt"].(M)["provenance"].(M)
		digest, err := signedDigest(provenanceDomain, envelope["payload"].(M))
		sig := mustHex(text(envelope, "signature", "value"))
		if err != nil || !ecdsa.Verify(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, digest,
			new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Errorf("does not verify: %v (%v)", c.(M)["name"], err)
			continue
		}
		good++
	}
	if good != 75 {
		t.Fatalf("%d of 75 vectors verified", good)
	}
}

func TestCanonicalBytes(t *testing.T) {
	got, err := canonicalJSON(parseJSON([]byte(`{"b": [1, true, null, "a\"\\\né"], "a": {"z": -5, "é": 0}}`)))
	if want := `{"a":{"z":-5,"é":0},"b":[1,true,null,"a\"\\\u000aé"]}`; err != nil || got != want {
		t.Fatalf("got %s (%v)\nwant %s", got, err, want)
	}
	for _, bad := range []string{`{"n": 1.5}`, `{"n": 1e3}`, `{"n": 01}`, `{"n": -0}`} {
		if v := parseJSON([]byte(bad)); v != nil {
			if text, err := canonicalJSON(v); err == nil {
				t.Errorf("%s was given canonical bytes: %s", bad, text)
			}
		}
	}
}

// A signed job, as finishJob leaves it, and the pins its verifier holds.
func signedJob(t *testing.T) (M, pins, string) {
	t.Setenv("GATE_HOME", t.TempDir())
	if code := cmdEnrol(); code != exitOK {
		t.Fatal("could not enrol")
	}
	key, err := loadReceiptKey()
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	r.write("a.txt", "a\n")
	sha := r.commit()
	verdict, err := writeVerdict("abc", sha, r.git("rev-parse", sha+"^{tree}"), "dd", M{"status": "pass", "checks": []M{{"id": "c", "status": "pass"}}})
	if err != nil {
		t.Fatal(err)
	}
	job := M{"id": "job-1", "repo": r.dir, "repo_key": "abc", "commit": sha, "workspace": "ws", "to": "build",
		"steps_digest": "dd", "nonce": strings.Repeat("n", 64), "class_a_sha256": verdict}
	if !finishJob(job, M{"status": "pass", "steps": []M{{"name": "build:1", "status": "pass", "key": "k1"}}}, now()) {
		t.Fatal("no result written")
	}
	host, _ := os.Hostname()
	raw, _ := os.ReadFile(p("jobs", "job-1", "result.json"))
	return parseJSON(raw), pins{hex.EncodeToString(key.public()), key.id, host, runtimeDigest()}, requestDigest(job)
}

func TestASignedReceiptVerifiesAndEveryChangeIsRefused(t *testing.T) {
	receipt, pin, request := signedJob(t)
	nonce := strings.Repeat("n", 64)
	check := func(r M, p pins, nonce, request, job string) string {
		_, code, _ := verifyReceipt(r, p, nonce, request, job)
		return code
	}
	if code := check(receipt, pin, nonce, request, "job-1"); code != "" {
		t.Fatalf("a good receipt was refused: %s", code)
	}
	reread := func() M {
		raw, _ := os.ReadFile(p("jobs", "job-1", "result.json"))
		return parseJSON(raw)
	}
	other := keyFromSecret(mustHex(strings.Repeat("09", 32)))
	cases := []struct {
		name, want string
		got        func() string
	}{
		{"a replayed receipt, offered for another nonce", "nonce", func() string { return check(receipt, pin, strings.Repeat("m", 64), request, "job-1") }},
		{"another request", "request", func() string { return check(receipt, pin, nonce, strings.Repeat("0", 64), "job-1") }},
		{"another job", "job", func() string { return check(receipt, pin, nonce, request, "job-2") }},
		{"another host", "host", func() string {
			return check(receipt, pins{pin.publicKey, pin.keyID, "elsewhere", pin.runtime}, nonce, request, "job-1")
		}},
		{"another gate program", "runtime", func() string {
			return check(receipt, pins{pin.publicKey, pin.keyID, pin.host, "ff"}, nonce, request, "job-1")
		}},
		{"another key pinned", "key", func() string {
			return check(receipt, pins{hex.EncodeToString(other.public()), other.id, pin.host, pin.runtime}, nonce, request, "job-1")
		}},
		{"a pin whose id is not its key's", "pin", func() string {
			return check(receipt, pins{pin.publicKey, other.id, pin.host, pin.runtime}, nonce, request, "job-1")
		}},
		{"no signature at all", "legacy", func() string { r := reread(); delete(r, "provenance"); return check(r, pin, nonce, request, "job-1") }},
		{"no publication claim", "legacy", func() string { r := reread(); delete(r, "publication"); return check(r, pin, nonce, request, "job-1") }},
		{"a status changed in the signed payload", "signature", func() string {
			r := reread()
			r["provenance"].(M)["payload"].(M)["result"].(M)["status"] = "pass!"
			return check(r, pin, nonce, request, "job-1")
		}},
		{"a status changed outside the envelope", "evidence", func() string { r := reread(); r["status"] = "fail"; return check(r, pin, nonce, request, "job-1") }},
		{"the claim passed off as the full statement", "schema", func() string {
			r := reread()
			r["provenance"] = r["publication"]
			return check(r, pin, nonce, request, "job-1")
		}},
		{"the claim's signature under the other domain", "signature", func() string {
			r := reread()
			r["publication"].(M)["signature"] = r["provenance"].(M)["signature"]
			return check(r, pin, nonce, request, "job-1")
		}},
		{"another algorithm named", "alg", func() string {
			r := reread()
			r["provenance"].(M)["signature"].(M)["alg"] = "none"
			return check(r, pin, nonce, request, "job-1")
		}},
	}
	for _, c := range cases {
		if got := c.got(); got != c.want {
			t.Errorf("%s: refused as %q, want %q", c.name, got, c.want)
		}
	}
}

// An enrolled machine whose key is gone refuses. It never goes back to
// writing unsigned results, and enrolling again does not make a new key.
func TestAnEnrolledMachineWithoutItsKeyRefuses(t *testing.T) {
	signedJob(t)
	if err := os.Remove(receiptKeyPath()); err != nil {
		t.Fatal(err)
	}
	job := M{"id": "job-2", "repo": t.TempDir(), "commit": "c", "workspace": "ws", "to": "build"}
	finishJob(job, M{"status": "pass", "steps": []M{}}, now())
	result := readJSON(p("jobs", "job-2", "result.json"))
	if str(result, "status") != "fail" || str(result, "outcome") != "infrastructure" || result["provenance"] != nil {
		t.Fatalf("a result that could not be signed was written as %v", result)
	}
	if got := execute(M{"repo": ".", "commit": "HEAD", "workspace": "ws", "to": "build"}, t.TempDir(), nil, nil); str(got, "status") != "refused" {
		t.Fatalf("a job on an enrolled machine without its key was not refused: %v", got)
	}
	if code := cmdEnrol(); code == exitOK || exists(receiptKeyPath()) {
		t.Fatal("enrolling again replaced a lost key")
	}
}

// On a machine that was never enrolled a result is unsigned, and a request
// that asks for a receipt is refused, not answered with an unsigned one.
func TestAReceiptAskedOfAnUnenrolledMachineIsRefused(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	finishJob(M{"id": "job-1"}, M{"status": "pass", "steps": []M{}}, now())
	if result := readJSON(p("jobs", "job-1", "result.json")); str(result, "status") != "pass" || result["provenance"] != nil {
		t.Fatalf("got %v", result)
	}
	got := execute(M{"repo": ".", "commit": "HEAD", "workspace": "ws", "to": "build", "nonce": "n"}, t.TempDir(), nil, nil)
	if str(got, "status") != "refused" || !strings.Contains(str(got, "reason"), "no-receipt-key") {
		t.Fatalf("got %v", got)
	}
}

// DECISIONS.md G6: with a key folder set at install, the key
// is there, not in the gate's home; the machine counts as enrolled; and a
// folder this account can write is refused for signing.
func TestAKeyFolderTheGateCanWriteIsNotSignedFrom(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	keyDir = t.TempDir()
	defer func() { keyDir = "" }()
	if !enrolled() {
		t.Fatal("a machine with an installed key folder must count as enrolled")
	}
	if code := cmdEnrol(); code != exitOK {
		t.Fatal("could not enrol")
	}
	if !exists(filepath.Join(keyDir, "key.json")) || exists(p("attestation", "key.json")) {
		t.Fatal("the key must be in the installed folder, not the gate's home")
	}
	if _, err := signingKey(); err == nil || !strings.Contains(err.Error(), "can be written by this account") {
		t.Fatalf("a writable key folder was signed from: %v", err)
	}
	if err := attest(M{"id": "j"}, M{"status": "pass"}); err == nil {
		t.Fatal("a result was attested from a writable key folder")
	}
}

// A receipt is not signed with empty Class A fields: a commit whose tree
// cannot be read, or a job without the verdict it was admitted on, fails.
func TestAReceiptIsNotSignedWithoutItsTreeOrItsVerdict(t *testing.T) {
	signedJob(t) // enrols this home
	r := newRepo(t)
	r.write("a.txt", "a\n")
	sha := r.commit()
	verdict, _ := writeVerdict("abc", sha, "t", "dd", M{"status": "pass", "checks": []M{}})
	for name, job := range map[string]M{
		"no tree":         {"id": "j2", "repo": t.TempDir(), "repo_key": "abc", "commit": sha, "class_a_sha256": verdict},
		"no verdict":      {"id": "j3", "repo": r.dir, "repo_key": "abc", "commit": sha},
		"another verdict": {"id": "j4", "repo": r.dir, "repo_key": "abc", "commit": sha, "class_a_sha256": strings.Repeat("0", 64)},
	} {
		if err := attest(job, M{"status": "pass"}); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	if err := attest(M{"id": "j5", "repo": r.dir, "repo_key": "abc", "commit": sha, "class_a_sha256": verdict}, M{"status": "pass"}); err != nil {
		t.Fatal(err)
	}
}
