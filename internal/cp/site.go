package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The web app's analytics and bot check. All of it is off until the platform's
// operator turns it on (docs/operations.md, "Analytics and the bot check"), so a
// self-hosted control plane sends nothing to Google, PostHog or Cloudflare.
//
// GET /api/v1/site tells the web app which analytics to load and the Turnstile
// widget's site key, so one build of the web app serves any control plane.
//
// With a Turnstile secret, sign-up, a forgotten password and the front page's
// use case form each need a token from the widget, which the control plane
// redeems with Cloudflare (siteverify). Sign-up is the target: every new
// account gets welcome credits. Sign-in keeps its guessing limits
// (throttle.go) and asks for no token.

const turnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

var (
	gaIDRe      = regexp.MustCompile(`^G-[A-Z0-9]{4,20}$`)
	siteKeyRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{4,100}$`)
	errBotCheck = errors.New("the bot check didn't pass")
)

// siteInfo is GET /api/v1/site. Empty fields are off.
type siteInfo struct {
	Analytics siteAnalytics `json:"analytics"`
	Turnstile string        `json:"turnstile,omitempty"` // the widget's site key
}

type siteAnalytics struct {
	Google  string       `json:"google,omitempty"` // a Google Analytics 4 measurement ID
	PostHog *postHogSite `json:"posthog,omitempty"`
}

type postHogSite struct {
	Key  string `json:"key"`
	Host string `json:"host"`
}

// siteSettings checks the operator's values once, at start. A value that
// doesn't look right is left out, with a log line, rather than written into
// the web app's pages.
func siteSettings(cfg Config) siteInfo {
	var out siteInfo
	switch ga := strings.TrimSpace(cfg.GoogleAnalytics); {
	case ga == "":
	case gaIDRe.MatchString(ga):
		out.Analytics.Google = ga
	default:
		log.Printf("site: GOOGLE_ANALYTICS %q isn't a measurement ID (G-…): Google Analytics stays off", ga)
	}
	if key := strings.TrimSpace(cfg.PostHogKey); key != "" {
		host := strings.TrimRight(strings.TrimSpace(cfg.PostHogHost), "/")
		if host == "" {
			host = "https://us.i.posthog.com"
		}
		u, err := url.Parse(host)
		switch {
		case !siteKeyRe.MatchString(key):
			log.Printf("site: POSTHOG_KEY doesn't look like a project key: PostHog stays off")
		case err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "":
			log.Printf("site: POSTHOG_HOST %q isn't an https address like https://eu.i.posthog.com: PostHog stays off", host)
		default:
			out.Analytics.PostHog = &postHogSite{Key: key, Host: host}
		}
	}
	site, secret := strings.TrimSpace(cfg.TurnstileSiteKey), strings.TrimSpace(cfg.TurnstileSecret)
	switch {
	case site == "" && secret == "":
	case site == "" || !siteKeyRe.MatchString(site):
		// Without a widget no form could pass, so nobody could sign up.
		log.Printf("site: TURNSTILE_SITE_KEY is missing or malformed: the bot check stays off")
	case secret == "":
		log.Printf("site: TURNSTILE_SITE_KEY without TURNSTILE_SECRET: the web app shows the widget, but nothing checks its tokens")
		out.Turnstile = site
	default:
		out.Turnstile = site
	}
	return out
}

// handleSite: GET /api/v1/site, for the web app as it starts.
func (s *Server) handleSite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, 200, s.siteInfo)
}

// passedBotCheck says whether a form's request may go on. When the platform
// checks for bots and token doesn't pass, it has written why and answers
// false. page is the web app's page with the form.
//
// No token at all comes from a script, a web page loaded before the check was
// turned on, or the desktop app's own sign-up form, which has no widget: all
// are sent to the website.
func (s *Server) passedBotCheck(w http.ResponseWriter, r *http.Request, token, what, page string) bool {
	if s.botCheck == nil {
		return true
	}
	if strings.TrimSpace(token) == "" {
		where := "the website"
		if base := strings.TrimRight(s.cfg.PublicURL, "/"); base != "" {
			where = base + page
		}
		fail(w, 400, "this needs the bot check of the website: reload the page, or go to "+where)
		return false
	}
	err := s.botCheck(r.Context(), token, s.trustedIP(r))
	switch {
	case err == nil:
		return true
	case errors.Is(err, errBotCheck):
		log.Printf("site: %s refused: %v", what, err)
		fail(w, 400, "the bot check didn't pass: reload the page and try again")
	default:
		log.Printf("site: %s: couldn't check for a bot: %v", what, err)
		fail(w, 503, "the bot check couldn't be reached: try again in a minute")
	}
	return false
}

// turnstileCheck redeems a widget's token with Cloudflare. A token Cloudflare
// refuses is errBotCheck; anything else (Cloudflare unreachable, a wrong
// secret) is another error, which the person can't fix by trying again.
func turnstileCheck(client *http.Client, secret, verifyURL string) func(ctx context.Context, token, ip string) error {
	return func(ctx context.Context, token, ip string) error {
		if len(token) > 2048 { // Cloudflare's own limit
			return fmt.Errorf("%w (a token of %d characters)", errBotCheck, len(token))
		}
		form := url.Values{"secret": {secret}, "response": {token}}
		if ip != "" {
			form.Set("remoteip", ip)
		}
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "POST", verifyURL, strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "meshly-control-plane")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var out struct {
			Success bool     `json:"success"`
			Codes   []string `json:"error-codes"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
			return fmt.Errorf("siteverify answered %s: %v", resp.Status, err)
		}
		if out.Success {
			return nil
		}
		for _, c := range out.Codes {
			switch c {
			case "missing-input-secret", "invalid-input-secret", "bad-request", "internal-error":
				return fmt.Errorf("siteverify: %s", strings.Join(out.Codes, ", "))
			}
		}
		return fmt.Errorf("%w (%s)", errBotCheck, strings.Join(out.Codes, ", "))
	}
}
