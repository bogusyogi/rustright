// Signed receipts: the rustright.provenance.v1 envelope and the publication
// claim, their canonical bytes, the host's key, and the offline check.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	provenanceSchema, provenanceDomain   = "rustright.provenance.v1", "rustright-provenance-v1\n"
	publicationSchema, publicationDomain = "rustright.publication-claim.v1", "rustright-publication-claim-v1\n"
)

var wholeNumber = regexp.MustCompile(`^(0|-?[1-9][0-9]{0,17})$`)

// canonical writes a value the one way every signer and verifier agrees on:
// keys in byte order, no spaces, only the escapes JSON requires. A number
// that is not a plain integer has no agreed spelling and is refused.
func canonical(out *strings.Builder, v any) error {
	switch x := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		fmt.Fprintf(out, "%t", x)
	case json.Number:
		if !wholeNumber.MatchString(string(x)) {
			return fmt.Errorf("the number %s is not a plain integer", x)
		}
		out.WriteString(string(x))
	case int, int64:
		fmt.Fprintf(out, "%d", x)
	case string:
		if !utf8.ValidString(x) {
			return fmt.Errorf("a string is not UTF-8")
		}
		out.WriteByte('"')
		for _, r := range x {
			switch {
			case r == '"' || r == '\\':
				out.WriteByte('\\')
				out.WriteRune(r)
			case r < 0x20:
				fmt.Fprintf(out, `\u%04x`, r)
			default:
				out.WriteRune(r)
			}
		}
		out.WriteByte('"')
	case []any:
		out.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := canonical(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case M:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			_ = canonical(out, k)
			out.WriteByte(':')
			if err := canonical(out, x[k]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("a %T cannot be signed", v)
	}
	return nil
}

func canonicalJSON(v any) (string, error) {
	var out strings.Builder
	err := canonical(&out, v)
	return out.String(), err
}

func sha256Hex(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// signedDigest is SHA-256 of a domain line and the canonical payload. Each
// kind of statement has its own domain, so one never passes for another.
func signedDigest(domain string, payload M) ([]byte, error) {
	text, err := canonicalJSON(payload)
	sum := sha256.Sum256([]byte(domain + text))
	return sum[:], err
}

// parseJSON keeps numbers as written, so what is checked is what was signed.
func parseJSON(raw []byte) M {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v M
	if d.Decode(&v) != nil || d.More() {
		return nil
	}
	return v
}

// -- the host's key ------------------------------------------------------------

type receiptKey struct {
	private *ecdsa.PrivateKey
	id      string
}

// keyDir is set by the install (go build -ldflags "-X main.keyDir=PATH"): a
// folder outside the gate's home that only an administrator can write. The
// key and the enrolment mark then live there, the machine always counts as
// enrolled, and the gate does not sign while it could write that folder itself.
var keyDir string

func attestationPath(name string) string {
	if keyDir != "" {
		return filepath.Join(keyDir, name)
	}
	return p("attestation", name)
}

func receiptKeyPath() string { return attestationPath("key.json") }

// enrolledPath marks a machine the owner enrolled. From then on a missing key
// or a missing signature refuses; it is never read as "this machine does not sign".
func enrolledPath() string { return attestationPath("enrolled") }

func enrolled() bool { return keyDir != "" || exists(enrolledPath()) }

// signingKey is the key a job is signed with, refused if this process could
// write the folder the install put it in.
func signingKey() (*receiptKey, error) {
	if keyDir != "" {
		if f, err := os.CreateTemp(keyDir, ".probe"); err == nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			return nil, fmt.Errorf("the key folder %s can be written by this account; only an administrator may", keyDir)
		}
	}
	return loadReceiptKey()
}

func keyFromSecret(secret []byte) *receiptKey {
	key := &ecdsa.PrivateKey{D: new(big.Int).SetBytes(secret)}
	key.Curve = elliptic.P256()
	key.X, key.Y = key.Curve.ScalarBaseMult(secret)
	k := &receiptKey{private: key}
	k.id = sha256Hex(k.public())
	return k
}

func (k *receiptKey) public() []byte {
	return elliptic.Marshal(elliptic.P256(), k.private.X, k.private.Y)
}

// loadReceiptKey reads the host's key. A key file that is missing or cannot
// be used is an error, never "no key".
func loadReceiptKey() (*receiptKey, error) {
	raw, err := os.ReadFile(receiptKeyPath())
	if err != nil {
		return nil, err
	}
	record := parseJSON(raw)
	secret, err := hex.DecodeString(str(record, "secretKey"))
	if err != nil || len(secret) != 32 {
		return nil, fmt.Errorf("%s holds no P-256 secret", receiptKeyPath())
	}
	key := keyFromSecret(secret)
	if str(record, "keyId") != key.id {
		return nil, fmt.Errorf("%s: keyId does not match the key", receiptKeyPath())
	}
	return key, nil
}

// envelope signs a payload into the object a receipt carries.
func (k *receiptKey) envelope(schema, domain string, payload M) (M, error) {
	digest, err := signedDigest(domain, payload)
	if err != nil {
		return nil, err
	}
	r, s, err := ecdsa.Sign(rand.Reader, k.private, digest)
	if err != nil {
		return nil, err
	}
	value := make([]byte, 64)
	r.FillBytes(value[:32])
	s.FillBytes(value[32:])
	return M{"schema": schema, "payload": payload,
		"signature": M{"alg": "ES256", "keyId": k.id, "value": hex.EncodeToString(value)}}, nil
}

var runtimeDigestOnce string

// runtimeDigest is the SHA-256 of this gate program: the runtime a verifier pins.
func runtimeDigest() string {
	if runtimeDigestOnce == "" {
		self, _ := os.Executable()
		raw, _ := os.ReadFile(self)
		runtimeDigestOnce = sha256Hex(raw)
	}
	return runtimeDigestOnce
}

// requestDigest is what a caller can compute again from what it asked for.
func requestDigest(job M) string {
	text, _ := canonicalJSON(M{"repoKey": str(job, "repo_key"), "commit": str(job, "commit"),
		"workspace": str(job, "workspace"), "to": str(job, "to"), "nonce": str(job, "nonce")})
	return sha256Hex([]byte(text))
}

// contractStatus is a job's ending in the receipt contract's own words, the
// ones its consumers compare. The gate's word is kept beside it as outcome.
func contractStatus(status string) string {
	return map[string]string{"pass": "SUCCEEDED", "fail": "FAILED", "cancelled": "CANCELLED", "refused": "REJECTED", "interrupted": "FAILED"}[status]
}

// attest signs a job's result on an enrolled machine: the full envelope, and
// the publication claim, which holds no path and no command.
func attest(job, result M) error {
	if !enrolled() {
		return nil // never enrolled: the result is a local observation and says so by having no signature
	}
	key, err := signingKey()
	if err != nil {
		return fmt.Errorf("this machine is enrolled and its receipt key cannot be used: %v", err)
	}
	host, _ := os.Hostname()
	tree, err := treeOf(str(job, "repo"), str(job, "commit"))
	if err != nil {
		return fmt.Errorf("the commit's tree cannot be read: %v", err)
	}
	steps, unchanged := []any{}, str(result, "snapshot") != ""
	for _, step := range objs(result["steps"]) {
		steps = append(steps, M{"name": str(step, "name"), "status": str(step, "status"), "inputs": str(step, "key")})
		if in := str(step, "passed_in"); in != "" {
			steps[len(steps)-1].(M)["passedIn"], steps[len(steps)-1].(M)["passedBy"] = in, str(step, "passed_by")
		}
		unchanged = unchanged && str(step, "reason") != "edited-the-commit"
	}
	// The copy every step ran in, and whether each step left it as the
	// commit (checked after each step that ran); and the Class A verdict
	// the job was admitted on, by the digest it carries (writeVerdict).
	digest := str(job, "class_a_sha256")
	verdict := p("verdicts", str(job, "repo_key"), str(job, "commit"), digest+".json")
	if raw, err := os.ReadFile(verdict); err != nil || digest == "" || sha256Hex(raw) != digest {
		return fmt.Errorf("the Class A verdict the job was admitted on cannot be read")
	}
	gate := M{"commit": str(job, "commit"), "tree": tree, "snapshot": str(result, "snapshot"), "snapshotUnchanged": unchanged,
		"classA": verdict, "classASha256": digest}
	ms := func(v any) any {
		if f, ok := v.(float64); ok {
			return int64(f * 1000)
		}
		return nil
	}
	exit := either(result["status"] == "pass", 0, 1)
	status := contractStatus(str(result, "status"))
	payload := M{"keyId": key.id, "host": host, "broker": M{"brokerDigest": runtimeDigest(), "version": version},
		"jobId": str(result, "job"), "nonce": str(job, "nonce"), "requestDigest": requestDigest(job),
		"gate":    gate,
		"repoKey": str(job, "repo_key"), "workspace": str(job, "workspace"), "to": str(job, "to"),
		"policy":    M{"digest": str(job, "steps_digest"), "toolchain": str(result, "toolchain")},
		"result":    M{"status": status, "outcome": str(result, "outcome"), "exitCode": exit, "reason": str(result, "reason"), "steps": steps},
		"contained": ownershipMode(), "startedMs": ms(result["started"]), "endedMs": ms(result["ended"])}
	if result["provenance"], err = key.envelope(provenanceSchema, provenanceDomain, payload); err != nil {
		return err
	}
	text, _ := canonicalJSON(payload)
	claim := M{"schema": publicationSchema, "keyId": key.id, "host": host, "broker": payload["broker"],
		"jobId": payload["jobId"], "nonce": payload["nonce"], "gate": M{"commit": str(job, "commit"), "tree": tree},
		"result":  M{"status": status, "exitCode": exit},
		"command": str(job, "to"), "payloadSha256": sha256Hex([]byte(text))}
	result["publication"], err = key.envelope(publicationSchema, publicationDomain, claim)
	return err
}

// -- the offline check ---------------------------------------------------------

type pins struct{ publicKey, keyID, host, runtime string }

func text(m any, path ...string) string {
	for _, key := range path {
		obj, _ := m.(M)
		m = obj[key]
	}
	s, _ := m.(string)
	return s
}

// verifyEnvelope checks one signed statement against pins the caller holds,
// never against anything the statement carries. It returns the payload, or
// the stable code of the first check that failed and a sentence about it.
func verifyEnvelope(envelope M, schema, domain string, pin pins) (M, string, string) {
	if envelope == nil {
		return nil, "legacy", "the receipt carries no " + schema + " statement"
	}
	payload, ok := envelope["payload"].(M)
	if text(envelope, "schema") != schema || !ok {
		return nil, "schema", "not a " + schema + " statement"
	}
	if text(envelope, "signature", "alg") != "ES256" {
		return nil, "alg", "the signature algorithm must be ES256"
	}
	point, err := hex.DecodeString(pin.publicKey)
	if err != nil || sha256Hex(point) != pin.keyID {
		return nil, "pin", "the pinned key id does not match the pinned public key"
	}
	if text(envelope, "signature", "keyId") != pin.keyID || text(payload, "keyId") != pin.keyID {
		return nil, "key", "not signed by the pinned key"
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), point)
	if x == nil {
		return nil, "pin", "the pinned public key is not a P-256 point"
	}
	sig, err := hex.DecodeString(text(envelope, "signature", "value"))
	digest, cerr := signedDigest(domain, payload)
	if err != nil || cerr != nil || len(sig) != 64 || !ecdsa.Verify(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y},
		digest, new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, "signature", "the signature does not verify"
	}
	if text(payload, "host") != pin.host {
		return nil, "host", "signed for another host"
	}
	if text(payload, "broker", "brokerDigest") != pin.runtime {
		return nil, "runtime", "signed by another gate program"
	}
	return payload, "", ""
}

// verifyReceipt checks a job's receipt: both statements, that they are about
// the job, nonce and request the caller expects, that the claim is of this
// payload, and that what the receipt repeats in the open is what was signed.
func verifyReceipt(receipt M, pin pins, nonce, request, job string) (M, string, string) {
	envelope, _ := receipt["provenance"].(M)
	payload, code, why := verifyEnvelope(envelope, provenanceSchema, provenanceDomain, pin)
	if code != "" {
		return nil, code, why
	}
	publication, _ := receipt["publication"].(M)
	claim, code, why := verifyEnvelope(publication, publicationSchema, publicationDomain, pin)
	if code != "" {
		return nil, code, "publication claim: " + why
	}
	signed, _ := canonicalJSON(payload)
	for _, check := range [][3]string{{"job", text(payload, "jobId"), job}, {"nonce", text(payload, "nonce"), nonce},
		{"request", text(payload, "requestDigest"), request}, {"job", text(claim, "jobId"), job}, {"nonce", text(claim, "nonce"), nonce},
		{"evidence", text(claim, "payloadSha256"), sha256Hex([]byte(signed))}, {"evidence", text(receipt, "job"), job},
		{"evidence", contractStatus(text(receipt, "status")), text(payload, "result", "status")}, {"evidence", text(receipt, "id"), job}, {"evidence", text(receipt, "outcome"), text(payload, "result", "outcome")},
		{"evidence", text(receipt, "commit"), text(payload, "gate", "commit")}, {"evidence", text(receipt, "workspace"), text(payload, "workspace")}} {
		if check[1] != check[2] {
			return nil, check[0], fmt.Sprintf("the %s is not the one expected, or the receipt differs from what was signed", check[0])
		}
	}
	if text(claim, "gate", "commit") != text(payload, "gate", "commit") || text(claim, "gate", "tree") != text(payload, "gate", "tree") ||
		text(claim, "result", "status") != text(payload, "result", "status") {
		return nil, "evidence", "the publication claim differs from the signed payload"
	}
	return payload, "", ""
}

// cmdEnrol is `gate enrol`: the owner's act. It makes this machine's receipt
// key if there is none, marks the machine enrolled, and prints the pins a
// verifier must hold. It never replaces a key: an enrolled machine whose key
// is gone stays refused until the owner restores it.
func cmdEnrol() int {
	ensureHome()
	key, err := loadReceiptKey()
	if os.IsNotExist(err) && !exists(enrolledPath()) {
		secret := make([]byte, 32)
		if _, err = rand.Read(secret); err == nil {
			key = keyFromSecret(secret)
			err = writeJSON(receiptKeyPath(), M{"keyId": key.id, "publicKey": hex.EncodeToString(key.public()), "secretKey": hex.EncodeToString(secret)})
			_ = os.Chmod(receiptKeyPath(), 0o600)
		}
	}
	if err == nil {
		err = os.WriteFile(enrolledPath(), []byte(key.id+"\n"), 0o644)
	}
	if err != nil {
		eprint("gate enrol: " + err.Error())
		return exitFailed
	}
	host, _ := os.Hostname()
	printJSON(M{"keyId": key.id, "publicKey": hex.EncodeToString(key.public()), "host": host, "brokerDigest": runtimeDigest()})
	return exitOK
}

// cmdVerifyReceipt is `gate verify-receipt`: offline, every pin from a flag.
func cmdVerifyReceipt(args []string) int {
	names := []string{"receipt", "public-key", "key-id", "host", "broker-digest", "nonce", "request-digest", "job-id"}
	a, err := parseArgs(args, names, nil)
	if err != nil || len(a.pos) != 0 || len(a.val) != len(names) {
		eprint("usage: gate verify-receipt --" + strings.Join(names, " <value> --") + " <value>")
		return exitUsage
	}
	raw, _ := os.ReadFile(a.one("receipt", ""))
	payload, code, why := verifyReceipt(parseJSON(raw), pins{a.one("public-key", ""), a.one("key-id", ""), a.one("host", ""), a.one("broker-digest", "")},
		a.one("nonce", ""), a.one("request-digest", ""), a.one("job-id", ""))
	if code != "" {
		printJSON(M{"ok": false, "code": code, "message": why})
		return exitFailed
	}
	printJSON(M{"ok": true, "payload": payload})
	return exitOK
}
