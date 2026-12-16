// Package wgkey makes and checks WireGuard keys (decision 0044). A private
// key is 32 random bytes, clamped as Curve25519 wants; its public key is the
// curve's base point multiplied by it. Both are written in base64, as wg(8)
// writes them.
package wgkey

import (
	"crypto/rand"
	"encoding/base64"
	"errors"

	"golang.org/x/crypto/curve25519"
)

// New makes a key pair.
func New() (priv, pub string, err error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", "", err
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	priv = base64.StdEncoding.EncodeToString(k[:])
	pub, err = Public(priv)
	return priv, pub, err
}

// Public is a private key's public key.
func Public(priv string) (string, error) {
	k, err := decode(priv)
	if err != nil {
		return "", err
	}
	p, err := curve25519.X25519(k, curve25519.Basepoint)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(p), nil
}

// Valid says whether key is a key as WireGuard writes one.
func Valid(key string) bool {
	_, err := decode(key)
	return err == nil
}

func decode(key string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(b) != 32 {
		return nil, errors.New("not a WireGuard key (32 bytes, base64)")
	}
	return b, nil
}
