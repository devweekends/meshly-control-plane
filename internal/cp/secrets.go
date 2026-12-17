package cp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Secrets: values an app needs that nobody should read back. They are stored
// encrypted (AES-256-GCM under the control plane's SECRETS_KEY) and never shown
// again. Where a secret goes depends on the cloud the app runs in:
//
//   - an organization's app runs on the organization's own servers, which it
//     trusts: every secret goes into the container as an environment variable;
//   - a community app runs on a stranger's machine. An API key (a secret with a
//     host) stays here: the container gets a stand-in token (ccs_…), and the
//     app's calls go through /egress, which swaps the token for the real key
//     and calls that one host (egress.go). A secret the app uses itself, such
//     as a signing key, cannot work that way: it goes into the container, and
//     the dashboard warns that the machine's owner can read it.

// vault seals secrets and signs stand-in tokens.
type vault struct {
	aead cipher.AEAD
	mac  []byte // the stand-in tokens' signing key, derived from SECRETS_KEY
}

// newVault reads SECRETS_KEY: 32 random bytes in base64. Without one the
// control plane keeps no secrets (nil vault), and apps get plain variables only.
func newVault(key string) (*vault, error) {
	if key == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("SECRETS_KEY must be 32 random bytes in base64 (openssl rand -base64 32)")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, raw)
	m.Write([]byte("meshly stand-in tokens"))
	return &vault{aead: aead, mac: m.Sum(nil)}, nil
}

const sealedPrefix = "v1:"

// seal encrypts a secret's value. Its id is bound in, so a sealed value copied
// to another secret's row does not open.
func (v *vault) seal(id, plain string) string {
	nonce := make([]byte, v.aead.NonceSize())
	rand.Read(nonce)
	return sealedPrefix + base64.StdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, []byte(plain), []byte(id)))
}

func (v *vault) open(id, sealed string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, sealedPrefix))
	n := v.aead.NonceSize()
	if err != nil || !strings.HasPrefix(sealed, sealedPrefix) || len(raw) < n {
		return "", fmt.Errorf("secret %s is not sealed", id)
	}
	plain, err := v.aead.Open(nil, raw[:n], raw[n:], []byte(id))
	if err != nil {
		return "", fmt.Errorf("secret %s does not open: was SECRETS_KEY changed?", id)
	}
	return string(plain), nil
}

// standIn is what a community app gets in place of an API key: it names the
// copy and the secret and is signed, so the control plane checks it without
// storing it, and it dies with the copy.
func (v *vault) standIn(instanceID, secretID string) string {
	return "ccs_" + instanceID + "." + secretID + "." + v.sign(instanceID, secretID)
}

func (v *vault) sign(instanceID, secretID string) string {
	m := hmac.New(sha256.New, v.mac)
	m.Write([]byte(instanceID + "|" + secretID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:22]
}

var standInRe = regexp.MustCompile(`ccs_(i-[0-9a-f]{1,32})\.(s-[0-9a-f]{1,32})\.([A-Za-z0-9_-]{22})`)

// checkStandIn says which copy and secret a token names, if its signature holds.
func (v *vault) checkStandIn(tok string) (instanceID, secretID string, ok bool) {
	m := standInRe.FindStringSubmatch(tok)
	if m == nil || m[0] != tok {
		return "", "", false
	}
	return m[1], m[2], hmac.Equal([]byte(m[3]), []byte(v.sign(m[1], m[2])))
}

// secretInput is a secret as a deploy request sends it.
type secretInput struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Host makes it an API key: the one host it may be sent to, such as
	// api.openai.com. Empty: the app uses the value itself.
	Host string `json:"host,omitempty"`
	// URLEnv, optional, is a variable set to the API's address, such as
	// OPENAI_BASE_URL: the API itself in an organization, /egress in the
	// community cloud. URLPath is added to it, such as /v1.
	URLEnv  string `json:"url_env,omitempty"`
	URLPath string `json:"url_path,omitempty"`
}

// Where a secret's value is, as the dashboard explains it.
const (
	secretInCP      = "control-plane" // a community API key: the app has a stand-in token
	secretInside    = "container"     // an organization's app: on its own servers
	secretInStrange = "visible"       // a community app uses it itself: the machine's owner can read it
)

// secretView is what anyone sees of a secret afterwards: never its value.
type secretView struct {
	Name     string `json:"name"`
	Host     string `json:"host,omitempty"`
	URLEnv   string `json:"url_env,omitempty"`
	URLPath  string `json:"url_path,omitempty"`
	Where    string `json:"where"`
	Uses     int64  `json:"uses"` // calls through /egress
	LastUsed int64  `json:"last_used,omitempty"`
}

// hostRe is an API's host name: letters, digits and dashes, with a dot and a
// top-level domain of letters, so never an IP address.
var hostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

var urlPathRe = regexp.MustCompile(`^(/[A-Za-z0-9._~!$&'()*+,;=:@%-]*)*$`)

const (
	maxSecrets     = 32
	maxSecretBytes = 8 << 10
)

// checkSecrets validates a deploy's secrets against its plain variables, and
// returns them tidied (a host written as https://API.example.com/ becomes
// api.example.com).
func (s *Server) checkSecrets(in []secretInput, env map[string]string) ([]secretInput, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if s.vault == nil {
		return nil, errors.New("this control plane has no SECRETS_KEY, so apps cannot have secrets yet")
	}
	if len(in) > maxSecrets {
		return nil, fmt.Errorf("at most %d secrets", maxSecrets)
	}
	taken := map[string]bool{}
	for k := range env {
		taken[k] = true
	}
	claim := func(name string) error {
		if !envKeyRe.MatchString(name) {
			return errors.New("secret names are letters, digits and _, not starting with a digit: " + name)
		}
		if taken[name] {
			return errors.New(name + " is set twice")
		}
		taken[name] = true
		return nil
	}
	out := make([]secretInput, 0, len(in))
	for _, x := range in {
		x.Name = strings.TrimSpace(x.Name)
		if err := claim(x.Name); err != nil {
			return nil, err
		}
		switch {
		case x.Value == "":
			return nil, errors.New(x.Name + " has no value")
		case len(x.Value) > maxSecretBytes:
			return nil, fmt.Errorf("%s is longer than %d KB", x.Name, maxSecretBytes>>10)
		case strings.ContainsAny(x.Value, "\r\n\x00"):
			return nil, errors.New(x.Name + " must be one line")
		}
		x.Host = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(x.Host)), "https://"), "/")
		if x.Host != "" {
			if !hostRe.MatchString(x.Host) || s.ownHost(x.Host) {
				return nil, fmt.Errorf("%s: the API's host is a name such as api.openai.com, without a port, path or IP address", x.Name)
			}
		}
		if x.URLEnv != "" || x.URLPath != "" {
			if x.Host == "" {
				return nil, errors.New(x.Name + ": an address variable is for API keys: set the API's host")
			}
			if x.URLEnv == "" {
				return nil, errors.New(x.Name + ": name the variable the address goes in, such as OPENAI_BASE_URL")
			}
			if err := claim(x.URLEnv); err != nil {
				return nil, err
			}
			if len(x.URLPath) > 200 || !urlPathRe.MatchString(x.URLPath) {
				return nil, errors.New(x.Name + ": the address path starts with / and has no spaces, such as /v1")
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// ownHost: the platform's own addresses are no API, and /egress never calls them.
func (s *Server) ownHost(h string) bool {
	for _, raw := range []string{s.publicURL(), s.dashboardURL(), strings.ReplaceAll(s.cfg.AppURL, "{name}.", "")} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue
		}
		own := strings.ToLower(u.Hostname())
		if h == own || strings.HasSuffix(h, "."+own) {
			return true
		}
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// egressURL is where a community app's API calls go.
func (s *Server) egressURL() string { return s.publicURL() + "/egress" }

// secretsOf lists an app's secrets, and where each one is.
func (s *Server) secretsOf(workloadID, orgID string) []secretView {
	out := []secretView{}
	rows, err := s.db.Query(`SELECT name, host, url_env, url_path, uses, last_used FROM secrets WHERE workload_id = ? ORDER BY name`, workloadID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var v secretView
		rows.Scan(&v.Name, &v.Host, &v.URLEnv, &v.URLPath, &v.Uses, &v.LastUsed)
		switch {
		case orgID != "":
			v.Where = secretInside
		case v.Host != "":
			v.Where = secretInCP
		default:
			v.Where = secretInStrange
		}
		out = append(out, v)
	}
	return out
}

// addSecrets puts a copy's secrets into its environment, as its cloud allows:
// real values for an organization; for a community app, stand-in tokens for
// API keys and real values for the rest.
func (s *Server) addSecrets(env map[string]string, workloadID, orgID, instanceID string) map[string]string {
	rows, err := s.db.Query(`SELECT id, name, host, url_env, url_path, value FROM secrets WHERE workload_id = ?`, workloadID)
	if err != nil {
		log.Printf("secrets: %v", err)
		return env
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, host, urlEnv, urlPath, sealed string
		rows.Scan(&id, &name, &host, &urlEnv, &urlPath, &sealed)
		if s.vault == nil {
			log.Printf("secrets: %s needs secrets, but this control plane has no SECRETS_KEY", instanceID)
			return env
		}
		if env == nil {
			env = map[string]string{}
		}
		if orgID == "" && host != "" {
			env[name] = s.vault.standIn(instanceID, id)
			if urlEnv != "" {
				env[urlEnv] = s.egressURL() + urlPath
			}
			continue
		}
		plain, err := s.vault.open(id, sealed)
		if err != nil {
			log.Printf("secrets: %v", err)
			continue
		}
		env[name] = plain
		if urlEnv != "" {
			env[urlEnv] = "https://" + host + urlPath
		}
	}
	return env
}

// handleSetSecret changes an API key that stays in the control plane: the next
// call through /egress carries the new value, with no restart. A secret inside
// the container changes only with a new deployment.
func (s *Server) handleSetSecret(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	var req struct {
		Value string `json:"value"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var id, host string
	if err := s.db.QueryRow(`SELECT id, host FROM secrets WHERE workload_id = ? AND name = ?`, rec.id, r.PathValue("secret")).Scan(&id, &host); err != nil {
		fail(w, 404, "no such secret")
		return
	}
	switch {
	case rec.orgID != "" || host == "":
		fail(w, 409, "this secret is inside the running app: change it with the app's other variables")
		return
	case req.Value == "" || len(req.Value) > maxSecretBytes || strings.ContainsAny(req.Value, "\r\n\x00"):
		fail(w, 400, fmt.Sprintf("the new value is one line of 1 byte to %d KB", maxSecretBytes>>10))
		return
	}
	if _, err := s.db.Exec(`UPDATE secrets SET value = ? WHERE id = ?`, s.vault.seal(id, req.Value), id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("web: %s changed %s's key %s", u.Email, rec.name, r.PathValue("secret"))
	writeJSON(w, 200, map[string]string{"changed": r.PathValue("secret")})
}
