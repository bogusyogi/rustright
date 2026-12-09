package main

// Owner step lists can be signed. The check is Gemini's (rustright-gate
// 2.3.1), applied here to each owner list: when <home>/owner.pub exists,
// an owner list is used only if <list>.sig is a valid signature of its
// exact bytes. An agent that can write the list cannot sign it.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
)

// ownerKeyPath is GATE_OWNER_KEY when the services were started with it,
// which lets the key live where agents cannot write; otherwise
// <home>/owner.pub.
func ownerKeyPath() string {
	if path := os.Getenv("GATE_OWNER_KEY"); path != "" {
		return path
	}
	return p("owner.pub")
}

func ownerKeySeen() string { return p("attestation", "owner-key-seen") }

// verifyOwnerList returns nil when the signature beside the list is good,
// or when this machine has never had an owner key. A key that is named but
// missing, a key that cannot be read, and a signature left beside a list
// whose key is gone all refuse the list: losing the key must never turn
// the check off.
func verifyOwnerList(path string, raw []byte) error {
	keyText, err := os.ReadFile(ownerKeyPath())
	if err != nil {
		if os.IsNotExist(err) && os.Getenv("GATE_OWNER_KEY") == "" && !exists(path+".sig") && !exists(ownerKeySeen()) {
			return nil // no key was ever installed here: lists are not signed on this machine
		}
		return fmt.Errorf("the owner key %s cannot be read (%v), so %s cannot be checked and is refused", ownerKeyPath(), err, path)
	}
	if !exists(ownerKeySeen()) { // remembered: losing the key and the signature together must not turn the check off
		_ = os.MkdirAll(p("attestation"), 0o755)
		_ = os.WriteFile(ownerKeySeen(), nil, 0o644)
	}
	block, _ := pem.Decode(keyText)
	if block == nil {
		return fmt.Errorf("%s is not a PEM public key", ownerKeyPath())
	}
	var key crypto.PublicKey
	if k, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		key = k
	} else if k, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		key = k
	} else {
		return fmt.Errorf("%s holds a key of a kind this gate cannot read", ownerKeyPath())
	}
	sigText, err := os.ReadFile(path + ".sig")
	if err != nil {
		return fmt.Errorf("this machine has an owner key, and %s has no signature beside it (%s.sig)", path, path)
	}
	text := strings.TrimSpace(string(sigText))
	var sig []byte
	for _, decode := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString, hex.DecodeString} {
		if d, err := decode(text); err == nil && len(d) >= 32 {
			sig = d
			break
		}
	}
	sum := sha256.Sum256(raw)
	good := false
	switch k := key.(type) {
	case ed25519.PublicKey:
		good = ed25519.Verify(k, raw, sig)
	case *ecdsa.PublicKey:
		good = ecdsa.VerifyASN1(k, sum[:], sig)
	case *rsa.PublicKey:
		good = rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil ||
			rsa.VerifyPSS(k, crypto.SHA256, sum[:], sig, nil) == nil
	}
	if !good {
		return fmt.Errorf("the signature of %s does not match it: the list was changed after the owner signed it, or was never signed by the owner", path)
	}
	return nil
}
