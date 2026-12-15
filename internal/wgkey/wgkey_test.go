package wgkey

import (
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// RFC 7748 section 6.1's Alice: her private key gives her public key; fresh
// pairs match themselves.
func TestKeys(t *testing.T) {
	b64 := func(h string) string {
		b, err := hex.DecodeString(h)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	priv := b64("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	want := b64("8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a")
	if pub, err := Public(priv); err != nil || pub != want {
		t.Fatalf("public key: %q %v, want %q", pub, err, want)
	}
	a, apub, err := New()
	if err != nil || !Valid(a) || !Valid(apub) || a == apub {
		t.Fatalf("new: %q %q %v", a, apub, err)
	}
	if p, _ := Public(a); p != apub {
		t.Fatal("a new pair's public key isn't its private key's")
	}
	if Valid("short") || Valid("") {
		t.Fatal("not keys")
	}
}
