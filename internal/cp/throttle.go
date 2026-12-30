package cp

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

// Guessing limits (decision 0043). Wrong passwords and wrong reset codes are
// counted per key in auth_failures: the email address with the visitor's
// address, the email address alone, and the visitor's address alone. Past a
// key's allowance in the last hour, each further try waits, 30 seconds after
// the last failure, doubling each time up to 15 minutes. An account is never
// locked: resetting the password always works and clears the waits, and
// Google and GitHub sign-ins don't count.
//
// The pair key takes the first, small allowance, so someone guessing from
// elsewhere doesn't make the owner wait. Without a trusted visitor address
// (CLIENT_IP_HEADER) there is only the email key, with a middle allowance.

const (
	failWindow = time.Hour
	firstWait  = 30 * time.Second
	maxWait    = 15 * time.Minute
)

type limitKey struct {
	key     string
	allowed int // failures in failWindow before waits start
}

// signinKeys are the keys a password try for email counts against.
func signinKeys(kind, emailHash, ip string) []limitKey {
	if ip == "" {
		return []limitKey{{kind + ":e:" + emailHash, 10}}
	}
	return []limitKey{{kind + ":p:" + emailHash + ":" + ip, 5}, {kind + ":e:" + emailHash, 30}, {kind + ":i:" + ip, 100}}
}

// waitFor is how long a try must still wait under keys: 0 means go ahead.
func (s *Server) waitFor(keys []limitKey, now time.Time) time.Duration {
	var longest time.Duration
	for _, k := range keys {
		var n int
		var last int64
		s.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(at), 0) FROM auth_failures WHERE key = ? AND at > ?`,
			k.key, now.Add(-failWindow).UnixMilli()).Scan(&n, &last)
		if n < k.allowed {
			continue
		}
		wait := maxWait
		if over := n - k.allowed; over < 5 { // 30 s, 1, 2, 4, 8 min, then 15
			wait = min(firstWait<<over, maxWait)
		}
		if left := time.UnixMilli(last).Add(wait).Sub(now); left > longest {
			longest = left
		}
	}
	return longest
}

// failed counts a wrong try against keys, and forgets failures past the window.
func (s *Server) failed(keys []limitKey, now time.Time) {
	for _, k := range keys {
		s.db.Exec(`INSERT INTO auth_failures(key, at) VALUES(?,?)`, k.key, now.UnixMilli())
	}
	s.db.Exec(`DELETE FROM auth_failures WHERE at < ?`, now.Add(-failWindow).UnixMilli())
}

// forgive clears the failures counted under keys that start with prefix.
func (s *Server) forgive(prefix string) {
	s.db.Exec(`DELETE FROM auth_failures WHERE key LIKE ?`, prefix+"%")
}

// tooMany answers 429 with how long to wait.
func tooMany(w http.ResponseWriter, wait time.Duration, what string) {
	w.Header().Set("Retry-After", fmt.Sprint(int(upToSecond(wait)/time.Second)))
	fail(w, 429, what+": try again in "+waitWords(wait))
}

// upToSecond rounds a wait up, so a try made when it says is never early:
// 29.2 seconds left is "30 seconds". At least 1 second.
func upToSecond(d time.Duration) time.Duration {
	return max((d+time.Second-1)/time.Second*time.Second, time.Second)
}

// waitWords: "40 seconds", "2 minutes", rounded up.
func waitWords(d time.Duration) string {
	if d = upToSecond(d); d == time.Second {
		return "1 second"
	} else if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(d/time.Second))
	}
	m := int((d + time.Minute - 1) / time.Minute)
	if m == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", m)
}

// trustedIP is the visitor's address as far as this server can be sure of
// it, for limits and the security log: the one the proxy in front vouches for
// (CLIENT_IP_HEADER), or the connection's own when nothing is in front.
// Behind a proxy that vouches for nothing every visitor would share its
// address, so then there is none (""): limits count only the email keys, and
// the security log records no address.
func (s *Server) trustedIP(r *http.Request) string {
	if s.cfg.ClientIPHeader != "" {
		return s.visitorIP(r)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsLoopback() || r.Header.Get("X-Forwarded-For") != "" {
		return ""
	}
	return host
}

// emailKey stands for an email address in limits and reset requests, keyed so
// the table doesn't hold addresses that have no account.
func (s *Server) emailKey(email string) string {
	m := hmac.New(sha256.New, s.resetKey)
	m.Write([]byte("email\x00" + normEmail(email)))
	return hex.EncodeToString(m.Sum(nil))[:40]
}

// --- passwords seen in data breaches

const pwnedURL = "https://api.pwnedpasswords.com/range/"

// pwnedCheck asks Have I Been Pwned whether a password has leaked, sending
// only the first 5 characters of its SHA-1 hash (k-anonymity); the answer is
// padded so its size gives nothing away either. When the service can't be
// reached the password is allowed: an outage must not stop anyone.
func pwnedCheck(client *http.Client) func(ctx context.Context, pw string) bool {
	return func(ctx context.Context, pw string) bool {
		sum := sha1.Sum([]byte(pw))
		h := strings.ToUpper(hex.EncodeToString(sum[:]))
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", pwnedURL+h[:5], nil)
		req.Header.Set("Add-Padding", "true")
		req.Header.Set("User-Agent", "meshly-control-plane")
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("accounts: couldn't ask whether a password leaked (allowed): %v", err)
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			log.Printf("accounts: couldn't ask whether a password leaked (allowed): %s", resp.Status)
			return false
		}
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			suffix, count, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
			if ok && suffix == h[5:] && count != "0" { // padding lines count 0
				return true
			}
		}
		return false
	}
}

// newPasswordProblem says what is wrong with a new password, or "". old is the
// account's current hash ("" when it has none).
func (s *Server) newPasswordProblem(ctx context.Context, pw, old string) string {
	switch {
	case len(pw) < 8 || len(pw) > 200:
		return "use a password of 8 to 200 characters"
	case old != "" && passwordMatches(old, pw):
		return "that is your current password: choose a new one"
	case s.breached != nil && s.breached(ctx, pw):
		return "this password has appeared in a data breach, so attackers try it first: choose another"
	}
	return ""
}
