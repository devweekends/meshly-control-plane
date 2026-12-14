package cp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Email (decision 0043): the control plane sends a few emails of its own,
// such as a password reset, through Resend's API (RESEND_API_KEY) from
// MAIL_FROM. Without a key nothing is sent and resetting a password is off;
// MAIL_LOG=1 writes each email to the log instead, for local development
// (never in production: a reset link in a log lets whoever reads it in).
//
// Sending never holds up a request: each email goes in the background, at most
// mailSlots at a time, and is tried again on a network error, 429 or 5xx. A
// person who asked for a reset gets the same answer, just as fast, whether or
// not an email went (passwordreset.go).

const (
	resendURL    = "https://api.resend.com/emails"
	mailSlots    = 4 // emails on their way at once
	mailTries    = 4
	mailTimeout  = 15 * time.Second
	mailMaxDelay = time.Minute // the longest Retry-After waited for
)

// mail is one email: plain text and HTML, to one person. ID is unique to it,
// so a retry of a send Resend did take doesn't send it twice.
type mail struct {
	ID      string
	To      string
	Subject string
	Text    string
	HTML    string
	Kind    string // reset, set, none, changed: a tag in Resend, and in the log
}

type mailer interface {
	send(ctx context.Context, m mail) error
}

// newMailer is Resend with a key, the log with MAIL_LOG, or nil: no email.
func newMailer(cfg Config) mailer {
	switch {
	case cfg.ResendKey != "":
		from := cfg.MailFrom
		if from == "" {
			from = "Meshly <no-reply@meshlycloud.com>"
		}
		log.Printf("email: sent through Resend from %s", from)
		return &resendMailer{key: cfg.ResendKey, from: from, replyTo: cfg.MailReplyTo, url: resendURL,
			client: &http.Client{Timeout: mailTimeout}}
	case cfg.MailLog:
		log.Print("email: written to this log, not sent (MAIL_LOG): for development only")
		return logMailer{}
	}
	log.Print("email: off (no RESEND_API_KEY): people can't reset a forgotten password")
	return nil
}

// sendMail sends m in the background. A full set of slots waits, so a burst
// of emails goes out in turn; the rate limits in front keep bursts small.
func (s *Server) sendMail(m mail) {
	if s.mailer == nil {
		return
	}
	go func() {
		s.mailSlots <- struct{}{}
		defer func() { <-s.mailSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), mailTries*(mailTimeout+mailMaxDelay))
		defer cancel()
		if err := s.mailer.send(ctx, m); err != nil {
			log.Printf("email: %s to %s not sent: %v", m.Kind, maskEmail(m.To), err)
			return
		}
		log.Printf("email: %s sent to %s", m.Kind, maskEmail(m.To))
	}()
}

type resendMailer struct {
	key, from, replyTo, url string
	client                  *http.Client
}

// retryable is an error worth trying again, after wait when the answer said.
type retryable struct {
	err  error
	wait time.Duration
}

func (e retryable) Error() string { return e.err.Error() }

func (r *resendMailer) send(ctx context.Context, m mail) error {
	body := map[string]any{"from": r.from, "to": []string{m.To}, "subject": m.Subject, "text": m.Text, "html": m.HTML,
		"tags": []map[string]string{{"name": "kind", "value": m.Kind}}}
	if r.replyTo != "" {
		body["reply_to"] = r.replyTo
	}
	b, _ := json.Marshal(body)
	delay := 2 * time.Second
	var err error
	for try := 1; try <= mailTries; try++ {
		if err = r.post(ctx, m.ID, b); err == nil {
			return nil
		}
		re, ok := err.(retryable)
		if !ok || try == mailTries {
			break
		}
		wait := delay
		if re.wait > 0 {
			wait = min(re.wait, mailMaxDelay)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		delay *= 3
	}
	return err
}

func (r *resendMailer) post(ctx context.Context, id string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, "POST", r.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "meshly-control-plane")
	req.Header.Set("Idempotency-Key", id)
	resp, err := r.client.Do(req)
	if err != nil {
		return retryable{err: err}
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	// Resend answers {"statusCode":…,"name":…,"message":…}.
	var e struct{ Name, Message string }
	json.Unmarshal(msg, &e)
	err = fmt.Errorf("Resend %d %s: %s", resp.StatusCode, e.Name, e.Message)
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return retryable{err: err, wait: time.Duration(secs) * time.Second}
	}
	return err
}

// logMailer writes emails to the log (MAIL_LOG), for local development.
type logMailer struct{}

func (logMailer) send(_ context.Context, m mail) error {
	log.Printf("email (MAIL_LOG, not sent) to %s: %s\n%s", m.To, m.Subject, m.Text)
	return nil
}

// maskEmail keeps an address out of logs whole: a***@gmail.com.
func maskEmail(e string) string {
	name, domain, ok := strings.Cut(e, "@")
	if !ok || name == "" {
		return "***"
	}
	return name[:1] + "***@" + domain
}

// --- what the emails say

// mailParts fill an email's layout: a heading, paragraphs, at most one
// button, a code, and small print at the end.
type mailParts struct {
	Heading string
	Lines   []string
	Button  string
	Link    string
	Code    string // shown as 123 456
	After   []string
	Small   []string
	Site    string // the dashboard's name, such as meshlycloud.com
}

var mailHTML = template.Must(template.New("mail").Funcs(template.FuncMap{
	"spaced": func(c string) string {
		if len(c) == 6 {
			return c[:3] + " " + c[3:]
		}
		return c
	},
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><meta name="color-scheme" content="light"><title>{{.Heading}}</title></head>
<body style="margin:0;padding:0;background:#f4f4f5;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#18181b">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="background:#f4f4f5;padding:32px 16px"><tr><td align="center">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="max-width:520px;background:#ffffff;border:1px solid #e4e4e7;border-radius:12px">
<tr><td style="padding:28px 32px 0;font-size:18px;font-weight:700;letter-spacing:-0.02em">Meshly</td></tr>
<tr><td style="padding:20px 32px 0"><h1 style="margin:0;font-size:22px;line-height:30px;font-weight:600">{{.Heading}}</h1></td></tr>
{{range .Lines}}<tr><td style="padding:14px 32px 0;font-size:15px;line-height:23px;color:#3f3f46">{{.}}</td></tr>
{{end}}{{if .Button}}<tr><td style="padding:24px 32px 0"><a href="{{.Link}}" style="display:inline-block;background:#18181b;color:#ffffff;text-decoration:none;font-size:15px;font-weight:600;padding:12px 22px;border-radius:8px">{{.Button}}</a></td></tr>
{{end}}{{if .Code}}<tr><td style="padding:22px 32px 0;font-size:15px;line-height:23px;color:#3f3f46">Or enter this code on the page you came from:</td></tr>
<tr><td style="padding:8px 32px 0"><span style="display:inline-block;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:28px;font-weight:700;letter-spacing:0.12em;background:#f4f4f5;border-radius:8px;padding:10px 16px">{{spaced .Code}}</span></td></tr>
{{end}}{{range .After}}<tr><td style="padding:14px 32px 0;font-size:15px;line-height:23px;color:#3f3f46">{{.}}</td></tr>
{{end}}<tr><td style="padding:24px 32px 28px">{{range .Small}}<p style="margin:10px 0 0;font-size:13px;line-height:20px;color:#71717a">{{.}}</p>{{end}}</td></tr>
</table>
<p style="margin:16px 0 0;font-size:12px;color:#a1a1aa">Meshly · {{.Site}}</p>
</td></tr></table></body></html>`))

// render makes an email's HTML and plain text from its parts.
func (p mailParts) render() (html, text string) {
	var b bytes.Buffer
	if err := mailHTML.Execute(&b, p); err != nil {
		log.Printf("email: template: %v", err)
	}
	var t strings.Builder
	t.WriteString(p.Heading + "\n\n")
	for _, l := range p.Lines {
		t.WriteString(l + "\n\n")
	}
	if p.Button != "" {
		t.WriteString(p.Button + ":\n" + p.Link + "\n\n")
	}
	if p.Code != "" {
		t.WriteString("Or enter this code on the page you came from: " + p.Code + "\n\n")
	}
	for _, l := range p.After {
		t.WriteString(l + "\n\n")
	}
	for _, l := range p.Small {
		t.WriteString(l + "\n\n")
	}
	t.WriteString("Meshly · " + p.Site + "\n")
	return b.String(), t.String()
}
