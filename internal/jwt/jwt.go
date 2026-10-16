// Package jwt signs the small HS256 tokens Piko checks on agent tunnels.
package jwt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"time"
)

// PikoToken returns a token that lets its holder serve (upstream port) or reach
// (proxy port) only the given endpoints. Piko reads the "piko.endpoints" claim.
func PikoToken(secret []byte, endpoints []string, ttl time.Duration) (string, int64) {
	now := time.Now()
	exp := now.Add(ttl).Unix()
	if endpoints == nil {
		endpoints = []string{}
	}
	header := map[string]string{"alg": "HS256", "typ": "JWT"}
	claims := map[string]any{
		"iat":  now.Unix(),
		"exp":  exp,
		"piko": map[string]any{"endpoints": endpoints},
	}
	enc := base64.RawURLEncoding
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	unsigned := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(unsigned))
	return unsigned + "." + enc.EncodeToString(mac.Sum(nil)), exp
}
