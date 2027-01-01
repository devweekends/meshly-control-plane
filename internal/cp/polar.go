package cp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Paying by card through Polar (https://polar.sh), a paymentProvider. Polar is
// the seller of record: the buyer pays on its page, and it adds the tax, takes
// the card and sends its own receipt. Each pack is a one-time product there
// (polarsetup.go makes them). What counts as paid is only its signed webhook:
// the buyer coming back from its page proves nothing.

// PolarConfig is the Polar account credits are sold through; an empty Token is
// none. "controlplane polar-setup" fills it in.
type PolarConfig struct {
	// API is Polar's address: empty = PolarAPI. Its sandbox, where test cards
	// pay, is PolarSandboxAPI: never on a server people use, since a payment
	// there costs nothing and the credits are real.
	API string
	// Token is an organization access token that may create checkouts.
	Token string
	// WebhookSecret is what Polar signs its webhooks with (whsec_...).
	WebhookSecret string
	// Products are the packs' products: "usd-5=<product id>,usd-10=<product id>".
	Products string
}

const (
	PolarAPI        = "https://api.polar.sh"
	PolarSandboxAPI = "https://sandbox-api.polar.sh"
	// polarVersion is the shape of what Polar sends and takes; its webhook
	// endpoint is made with the same one.
	polarVersion = "2026-10"
	// polarPaymentKey is the metadata a checkout and its order carry: our
	// payment's id.
	polarPaymentKey = "meshly_payment"
	// polarClockSkew is how far a webhook's time may be from ours: an older one
	// may be a recording sent again.
	polarClockSkew = 5 * time.Minute
)

// polarClient calls Polar's API.
type polarClient struct {
	api, token string
	http       *http.Client
}

func newPolarClient(api, token string) (*polarClient, error) {
	if api == "" {
		api = PolarAPI
	}
	u, err := url.Parse(api)
	if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return nil, fmt.Errorf("POLAR_API %q is not an https address", api)
	}
	return &polarClient{api: strings.TrimSuffix(api, "/"), token: token, http: &http.Client{Timeout: 15 * time.Second}}, nil
}

// call sends in as JSON (nil = no body) and decodes the answer into out. An
// error carries Polar's own words, which never hold the token.
func (c *polarClient) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Polar-Version", polarVersion)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		said := strings.Join(strings.Fields(string(b)), " ")
		if len(said) > 300 {
			said = said[:300] + "..."
		}
		return fmt.Errorf("polar answered %d to %s %s: %s", res.StatusCode, method, strings.SplitN(path, "?", 2)[0], said)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// polarPay is the paymentProvider.
type polarPay struct {
	*polarClient
	secret   []byte            // the webhook's key
	products map[string]string // pack id -> product id
}

// newPolar checks c against the packs on sale: every pack needs its product,
// or someone would pick one that can't be paid for.
func newPolar(c PolarConfig, packs []pack) (*polarPay, error) {
	cl, err := newPolarClient(c.API, c.Token)
	if err != nil {
		return nil, err
	}
	p := &polarPay{polarClient: cl}
	if p.secret, err = polarSecret(c.WebhookSecret); err != nil {
		return nil, err
	}
	if p.products, err = parsePolarProducts(c.Products); err != nil {
		return nil, err
	}
	for _, k := range packs {
		if p.products[k.ID] == "" {
			return nil, fmt.Errorf("POLAR_PRODUCTS has no product for the pack %s: run polar-setup again", k.ID)
		}
	}
	return p, nil
}

// polarSecret is the key in a webhook secret, as Standard Webhooks writes it:
// whsec_ and the key in base64.
func polarSecret(s string) ([]byte, error) {
	enc, ok := strings.CutPrefix(s, "whsec_")
	key, err := base64.StdEncoding.WithPadding(base64.NoPadding).DecodeString(strings.TrimRight(enc, "="))
	if !ok || err != nil || len(key) < 16 {
		return nil, errors.New("POLAR_WEBHOOK_SECRET is not a webhook secret (whsec_...)")
	}
	return key, nil
}

func parsePolarProducts(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, product, ok := strings.Cut(part, "=")
		if !ok || id == "" || product == "" {
			return nil, fmt.Errorf("POLAR_PRODUCTS: %q is not a pack's id = its product's id", part)
		}
		out[id] = product
	}
	return out, nil
}

// checkout opens a page on Polar for p. Our payment's id goes along and comes
// back with the order; the buyer's id, name and email are filled in for them.
func (p *polarPay) checkout(ctx context.Context, pay paymentRow, buyer account, back string) (string, string, error) {
	product := p.products[packID(pay.currency, pay.minor)]
	if product == "" {
		return "", "", fmt.Errorf("no Polar product for %s", money(pay.currency, pay.minor))
	}
	var out struct {
		ID       string `json:"id"`
		URL      string `json:"url"`
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := p.call(ctx, "POST", "/v1/checkouts/", map[string]any{
		"products":             []string{product},
		"currency":             strings.ToLower(pay.currency),
		"allow_discount_codes": false,
		"external_customer_id": buyer.ID,
		"customer_email":       buyer.Email,
		"customer_name":        buyer.Name,
		"metadata":             map[string]string{polarPaymentKey: pay.id},
		"success_url":          back + "?paid=" + url.QueryEscape(pay.id),
		"return_url":           back,
	}, &out); err != nil {
		return "", "", err
	}
	// A price changed on Polar would take other money than the page here said.
	if out.Amount != pay.minor || !strings.EqualFold(out.Currency, pay.currency) {
		return "", "", fmt.Errorf("the product for %s costs %s on Polar: run polar-setup again", money(pay.currency, pay.minor), money(strings.ToUpper(out.Currency), out.Amount))
	}
	if u, err := url.Parse(out.URL); err != nil || u.Host == "" || u.Scheme != "https" && !strings.HasPrefix(p.api, "http://") {
		return "", "", errors.New("polar answered no page to pay on")
	}
	return out.URL, out.ID, nil
}

// event reads a webhook: order.paid, and order.refunded once the whole order
// was (a refund someone asked for, or one Polar made ahead of a chargeback).
// Part of an order refunded takes no credits back: an admin decides that.
func (p *polarPay) event(h http.Header, body []byte) (providerEvent, error) {
	if err := p.signed(h, body, time.Now()); err != nil {
		return providerEvent{}, err
	}
	var e struct {
		Type string `json:"type"`
		Data struct {
			ID             string         `json:"id"`
			Paid           bool           `json:"paid"`
			Currency       string         `json:"currency"`
			NetAmount      int64          `json:"net_amount"`
			TotalAmount    int64          `json:"total_amount"`
			RefundedAmount int64          `json:"refunded_amount"`
			Metadata       map[string]any `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return providerEvent{}, err
	}
	payment, _ := e.Data.Metadata[polarPaymentKey].(string)
	ev := providerEvent{ID: h.Get("webhook-id"), Payment: payment, Ref: e.Data.ID, Minor: e.Data.TotalAmount, Currency: strings.ToUpper(e.Data.Currency)}
	switch {
	case payment == "": // something else the account sells
	case e.Type == "order.paid" && e.Data.Paid:
		ev.Kind = "paid"
	case e.Type == "order.refunded" && e.Data.RefundedAmount > 0 && e.Data.RefundedAmount >= e.Data.NetAmount:
		ev.Kind = "refunded"
	}
	return ev, nil
}

// signed checks a webhook as Standard Webhooks says: an HMAC of its id, its
// time and the raw body, and a time close to ours.
func (p *polarPay) signed(h http.Header, body []byte, now time.Time) error {
	id, at := h.Get("webhook-id"), h.Get("webhook-timestamp")
	secs, err := strconv.ParseInt(at, 10, 64)
	if id == "" || err != nil {
		return errors.New("no webhook headers")
	}
	if d := now.Sub(time.Unix(secs, 0)); d > polarClockSkew || d < -polarClockSkew {
		return fmt.Errorf("sent %s from now", d.Round(time.Second))
	}
	mac := hmac.New(sha256.New, p.secret)
	mac.Write([]byte(id + "." + at + "."))
	mac.Write(body)
	want := mac.Sum(nil)
	// More than one while the secret is being changed.
	for _, s := range strings.Fields(h.Get("webhook-signature")) {
		if v, ok := strings.CutPrefix(s, "v1,"); ok {
			if got, err := base64.StdEncoding.DecodeString(v); err == nil && hmac.Equal(got, want) {
				return nil
			}
		}
	}
	return errors.New("the signature is wrong")
}
