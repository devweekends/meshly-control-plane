package cp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Paying by card through Polar (polar.go), against a stand-in for its API.

const polarTestSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

// The example in the Standard Webhooks documentation: our reading of it is
// theirs, not only our own signer's.
func TestPolarSignatureIsStandardWebhooks(t *testing.T) {
	key, err := polarSecret(polarTestSecret)
	if err != nil {
		t.Fatal(err)
	}
	p := &polarPay{secret: key}
	h := http.Header{}
	h.Set("webhook-id", "msg_p5jXN8AQM9LWM0D4loKWxJek")
	h.Set("webhook-timestamp", "1614265330")
	h.Set("webhook-signature", "v1,AAAA v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=")
	body := []byte(`{"test": 2432232314}`)
	at := time.Unix(1614265330, 0)
	if err := p.signed(h, body, at.Add(4*time.Minute)); err != nil {
		t.Fatalf("their example: %v", err)
	}
	for _, late := range []time.Duration{6 * time.Minute, -6 * time.Minute} {
		if p.signed(h, body, at.Add(late)) == nil {
			t.Fatalf("taken %s from its time", late)
		}
	}
	if p.signed(h, []byte(`{"test": 2432232315}`), at) == nil {
		t.Fatal("a changed body was taken")
	}
	h.Set("webhook-id", "msg_other")
	if p.signed(h, body, at) == nil {
		t.Fatal("another id was taken")
	}
	for _, bad := range []string{"", "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "whsec_", "whsec_!!", "whsec_YWJj"} {
		if _, err := polarSecret(bad); err == nil {
			t.Fatalf("the secret %q was taken", bad)
		}
	}
}

// fakePolar keeps products, endpoints and checkouts as Polar does, and
// answers in its shapes.
type fakePolar struct {
	*httptest.Server
	mu        sync.Mutex
	products  []map[string]any
	endpoints []map[string]any
	checkouts []map[string]any
	secrets   int
	fail      int // answer this to the next checkout
}

func newFakePolar(t *testing.T) *fakePolar {
	f := &fakePolar{}
	answer := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	secret := func() string {
		f.secrets++
		return "whsec_" + base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "a secret of 24 bytes %03d", f.secrets))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/products/", func(w http.ResponseWriter, r *http.Request) {
		// One a page, so reading only the first would show.
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		items := []map[string]any{}
		if n >= 1 && n <= len(f.products) {
			items = append(items, f.products[n-1])
		}
		answer(w, 200, map[string]any{"items": items, "pagination": map[string]int{"total_count": len(f.products), "max_page": len(f.products)}})
	})
	mux.HandleFunc("POST /v1/products/", func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		json.NewDecoder(r.Body).Decode(&p)
		p["id"], p["is_archived"] = fmt.Sprintf("prod-%d", len(f.products)+1), false
		f.products = append(f.products, p)
		answer(w, 201, p)
	})
	mux.HandleFunc("GET /v1/webhooks/endpoints", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]any{"items": f.endpoints, "pagination": map[string]int{"max_page": 1}})
	})
	mux.HandleFunc("POST /v1/webhooks/endpoints", func(w http.ResponseWriter, r *http.Request) {
		var e map[string]any
		json.NewDecoder(r.Body).Decode(&e)
		e["id"] = fmt.Sprintf("end-%d", len(f.endpoints)+1)
		f.endpoints = append(f.endpoints, e)
		shown := map[string]any{"id": e["id"], "url": e["url"], "secret": secret()}
		answer(w, 201, shown)
	})
	mux.HandleFunc("PATCH /v1/webhooks/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"id": r.PathValue("id")})
	})
	mux.HandleFunc("PATCH /v1/webhooks/endpoints/{id}/secret", func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"id": r.PathValue("id"), "secret": secret()})
	})
	mux.HandleFunc("POST /v1/checkouts/", func(w http.ResponseWriter, r *http.Request) {
		if f.fail != 0 {
			code := f.fail
			f.fail = 0
			answer(w, code, map[string]any{"detail": "not today"})
			return
		}
		var c map[string]any
		json.NewDecoder(r.Body).Decode(&c)
		want := c["products"].([]any)[0]
		for _, p := range f.products {
			if p["id"] == want {
				price := p["prices"].([]any)[0].(map[string]any)
				c["amount"], c["currency"] = price["price_amount"], price["price_currency"]
			}
		}
		if c["amount"] == nil {
			answer(w, 422, map[string]any{"detail": "no such product"})
			return
		}
		c["id"] = fmt.Sprintf("chk-%d", len(f.checkouts)+1)
		c["url"] = f.URL + "/checkout/" + c["id"].(string)
		f.checkouts = append(f.checkouts, c)
		answer(w, 201, c)
	})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer polar_oat_test" || r.Header.Get("Polar-Version") != polarVersion {
			answer(w, 401, map[string]any{"error": "invalid_token"})
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

// selling is a server that sells the four packs through f.
func selling(t *testing.T, f *fakePolar) (*Server, string, *memMailer) {
	c, err := newPolarClient(f.URL, "polar_oat_test")
	if err != nil {
		t.Fatal(err)
	}
	packs, _ := parsePacks(defaultPacks)
	ids, err := c.packProducts(context.Background(), packs, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	var products []string
	for i, k := range packs {
		products = append(products, k.ID+"="+ids[i])
	}
	return withMail(t, func(c *Config) {
		c.Billing.Packs = defaultPacks
		c.Billing.Polar = PolarConfig{API: f.URL, Token: "polar_oat_test", WebhookSecret: polarTestSecret, Products: strings.Join(products, ",")}
	})
}

// order sends a signed webhook about payment, and answers the status.
func order(t *testing.T, base, event, kind, payment string, data map[string]any) int {
	t.Helper()
	d := map[string]any{"id": "ord-" + payment, "status": "paid", "paid": true, "currency": "usd", "net_amount": 500, "tax_amount": 75, "total_amount": 575,
		"refunded_amount": 0, "metadata": map[string]string{polarPaymentKey: payment}}
	for k, v := range data {
		d[k] = v
	}
	body, _ := json.Marshal(map[string]any{"type": kind, "timestamp": time.Now().UTC().Format(time.RFC3339), "api_version": polarVersion, "data": d})
	key, _ := polarSecret(polarTestSecret)
	at := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(event + "." + at + "." + string(body)))
	req, _ := http.NewRequest("POST", base+"/api/v1/payments/webhook/polar", bytes.NewReader(body))
	req.Header.Set("webhook-id", event)
	req.Header.Set("webhook-timestamp", at)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestPayByCard(t *testing.T) {
	f := newFakePolar(t)
	s, base, mails := selling(t, f)
	admin, carol := newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	c := welcomed(t, s, carol, "carol@example.com", roleConsumer)
	has := func(more int64, when string) {
		t.Helper()
		if kept, sum := balances(t, s, c.ID); kept != sum || kept != welcomeMC+more*1000 {
			t.Fatalf("%s: kept %d, ledger %d, want %d more than at the start", when, kept, sum, more*1000)
		}
	}

	var ps payments
	carol.do("GET", "/api/v1/payments", nil, &ps)
	if len(ps.Packs) != 4 || ps.Packs[0].Label != "$5" || ps.Packs[0].Credits != 5000 || ps.Packs[3].Label != "$50" || ps.Packs[3].Credits != 50_000 ||
		len(ps.Methods) != 1 || ps.Methods[0] != "polar" {
		t.Fatalf("what can be bought: %+v", ps)
	}
	buy := func(pack string) bought {
		t.Helper()
		var b bought
		if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": pack, "method": "polar"}, &b); code != 201 {
			t.Fatalf("buy %s: %d", pack, code)
		}
		return b
	}

	// The page Polar was asked for: this pack, this buyer, no discounts, and back to us.
	b := buy("usd-5")
	ask := f.checkouts[0]
	if b.CheckoutURL != f.URL+"/checkout/chk-1" || b.Payment.Method != "polar" || b.Payment.State != "waiting" ||
		ask["products"].([]any)[0] != "prod-1" || ask["amount"].(float64) != 500 || ask["external_customer_id"] != c.ID || ask["customer_email"] != "carol@example.com" ||
		ask["allow_discount_codes"] != false || ask["metadata"].(map[string]any)[polarPaymentKey] != b.Payment.ID ||
		!strings.HasSuffix(ask["success_url"].(string), "/credits?paid="+b.Payment.ID) || !strings.HasSuffix(ask["return_url"].(string), "/credits") {
		t.Fatalf("the checkout: %+v, asked %+v", b, ask)
	}

	// Nothing but a signed order.paid for the whole price gives credits.
	if code := order(t, base, "evt-1", "order.created", b.Payment.ID, nil); code != 200 {
		t.Fatalf("order.created: %d", code)
	}
	if code := order(t, base, "evt-2", "order.paid", b.Payment.ID, map[string]any{"paid": false}); code != 200 {
		t.Fatalf("not paid: %d", code)
	}
	if code := order(t, base, "evt-3", "order.paid", "", map[string]any{"metadata": map[string]any{}}); code != 200 {
		t.Fatalf("something else sold: %d", code)
	}
	res, err := http.Post(base+"/api/v1/payments/webhook/polar", "application/json", strings.NewReader(`{"type":"order.paid"}`))
	if err != nil || res.StatusCode != 401 {
		t.Fatalf("unsigned: %v %v", res, err)
	}
	res.Body.Close()
	has(0, "before paying")

	// Paid, told twice and once more as another event: once.
	for _, ev := range []string{"evt-4", "evt-4", "evt-5"} {
		if code := order(t, base, ev, "order.paid", b.Payment.ID, nil); code != 200 {
			t.Fatalf("paid: %d", code)
		}
	}
	has(5000, "paid")
	r := mails.next(t, "payment-receipt")
	if !strings.Contains(r.Text, "5,000 credits: $5 before tax") || !strings.Contains(r.Text, "Sold by: Polar, for Meshly") || !strings.Contains(r.Text, "Paid by: card") {
		t.Fatalf("the receipt: %s", r.Text)
	}
	mails.none(t, "one payment, one receipt")

	// The money can only go back on Polar; part of it takes no credits, all of it does.
	if code := admin.do("POST", "/api/v1/admin/payments/"+b.Payment.ID+"/refund", map[string]string{"note": "asked"}, nil); code != 400 {
		t.Fatalf("refunded here: %d", code)
	}
	order(t, base, "evt-6", "order.refunded", b.Payment.ID, map[string]any{"refunded_amount": 200})
	has(5000, "part refunded")
	if code := order(t, base, "evt-7", "order.refunded", b.Payment.ID, map[string]any{"refunded_amount": 500}); code != 200 {
		t.Fatalf("refunded: %d", code)
	}
	has(0, "refunded")
	mails.next(t, "payment-refund")

	// A refund that arrives before its payment waits for it.
	b = buy("usd-5")
	if code := order(t, base, "evt-8", "order.refunded", b.Payment.ID, map[string]any{"refunded_amount": 500}); code != 503 {
		t.Fatalf("a refund first: %d", code)
	}
	order(t, base, "evt-9", "order.paid", b.Payment.ID, nil)
	if code := order(t, base, "evt-8", "order.refunded", b.Payment.ID, map[string]any{"refunded_amount": 500}); code != 200 {
		t.Fatalf("the refund again: %d", code)
	}
	has(0, "refund and payment the wrong way round")
	mails.next(t, "payment-receipt")
	mails.next(t, "payment-refund")

	// The wrong money: no credits, and the admins hear. One of them may still give them.
	b = buy("usd-10")
	order(t, base, "evt-10", "order.paid", b.Payment.ID, map[string]any{"total_amount": 999})
	if m := mails.next(t, "payment-odd"); m.To != "admin@example.com" || !strings.Contains(m.Text, "$9.99") || !strings.Contains(m.Text, "$10") {
		t.Fatalf("the admins' email: %s", m.Text)
	}
	order(t, base, "evt-11", "order.paid", b.Payment.ID, map[string]any{"total_amount": 1000, "currency": "pkr"})
	mails.next(t, "payment-odd")
	has(0, "the wrong money")
	if code := admin.do("POST", "/api/v1/admin/payments/"+b.Payment.ID+"/confirm", map[string]string{}, nil); code != 200 {
		t.Fatalf("confirmed by hand: %d", code)
	}
	has(10_000, "confirmed by hand")
	mails.next(t, "payment-receipt")

	// Leaving the page and starting again drops the first; paying on it after
	// all still counts.
	first, second := buy("usd-25"), buy("usd-50")
	if p, _ := s.payment(first.Payment.ID); p.state != "cancelled" {
		t.Fatalf("the page they left: %s", p.state)
	}
	order(t, base, "evt-12", "order.paid", first.Payment.ID, map[string]any{"net_amount": 2500, "total_amount": 2500})
	has(35_000, "paid on the page they left")
	mails.next(t, "payment-receipt")
	s.db.Exec(`UPDATE payments SET created_at = created_at - ? WHERE id = ?`, checkoutExpiry.Milliseconds()+1000, second.Payment.ID)
	s.billingOnce(nowMS())
	if p, _ := s.payment(second.Payment.ID); p.state != "expired" {
		t.Fatalf("a page nobody paid on: %s", p.state)
	}

	// Polar down, or a price changed there: nobody is sent to pay.
	f.fail = 500
	if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": "usd-5", "method": "polar"}, nil); code != 502 {
		t.Fatalf("polar down: %d", code)
	}
	f.products[0]["prices"].([]any)[0].(map[string]any)["price_amount"] = 900.0
	if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": "usd-5", "method": "polar"}, nil); code != 502 {
		t.Fatalf("another price there: %d", code)
	}

	// Ten pages an hour; a waiting card page doesn't count against bank transfers.
	code := 201
	for i := 0; i < maxCheckouts && code == 201; i++ {
		code = carol.do("POST", "/api/v1/payments", map[string]string{"pack": "usd-10", "method": "polar"}, nil)
	}
	if code != 429 {
		t.Fatalf("page after page: %d", code)
	}
}

func TestPolarSetup(t *testing.T) {
	f := newFakePolar(t)
	env := filepath.Join(t.TempDir(), "meshly.env")
	before := "# the server\nPUBLIC_URL=https://cloud.example.com/\nBILLING_PACKS=USD 10=100000\nSECRETS_KEY=keep\n"
	if err := os.WriteFile(env, []byte(before), 0o640); err != nil {
		t.Fatal(err)
	}
	run := func(token string) (string, error) {
		var out bytes.Buffer
		err := PolarSetup(context.Background(), []string{"-env", env, "-api", f.URL}, strings.NewReader(token+"\n"), &out)
		return out.String(), err
	}
	for _, bad := range []string{"", "sk_live_1", "polar_oat_wrong"} {
		if _, err := run(bad); err == nil || bad != "" && strings.Contains(err.Error(), bad) {
			t.Fatalf("the token %q: %v", bad, err)
		}
	}
	if b, _ := os.ReadFile(env); string(b) != before {
		t.Fatalf("a failed run changed the file: %s", b)
	}

	out, err := run("polar_oat_test")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(env)
	file := string(b)
	if len(f.products) != 4 || f.products[0]["visibility"] != "private" || f.products[0]["name"] != "Meshly credits: 5,000" || len(f.endpoints) != 1 ||
		f.endpoints[0]["url"] != "https://cloud.example.com/api/v1/payments/webhook/polar" || f.endpoints[0]["format"] != "raw" {
		t.Fatalf("made on polar: %+v %+v", f.products, f.endpoints)
	}
	if envValue(file, "BILLING_PACKS") != defaultPacks || envValue(file, "POLAR_PRODUCTS") != "usd-5=prod-1,usd-10=prod-2,usd-25=prod-3,usd-50=prod-4" ||
		envValue(file, "POLAR_ACCESS_TOKEN") != "polar_oat_test" || envValue(file, "SECRETS_KEY") != "keep" || !strings.HasPrefix(file, "# the server\nPUBLIC_URL=") {
		t.Fatalf("the settings: %s", file)
	}
	secret := envValue(file, "POLAR_WEBHOOK_SECRET")
	if strings.Contains(out, "polar_oat_test") || secret == "" || strings.Contains(out, secret) || !strings.Contains(out, "On sale until now: USD 10=100000") {
		t.Fatalf("what it said: %s", out)
	}
	left, _ := filepath.Glob(env + ".bak-*")
	if st, _ := os.Stat(env); st.Mode().Perm() != 0o640 || len(left) != 1 {
		t.Fatalf("the file: %v, copies %v", st.Mode(), left)
	}
	if b, _ := os.ReadFile(left[0]); string(b) != before {
		t.Fatalf("the copy of the old file: %s", b)
	}
	// The server starts with what it wrote.
	packs, _ := parsePacks(envValue(file, "BILLING_PACKS"))
	if _, err := newPolar(PolarConfig{API: f.URL, Token: "polar_oat_test", WebhookSecret: secret, Products: envValue(file, "POLAR_PRODUCTS")}, packs); err != nil {
		t.Fatal(err)
	}

	// Again: the same products and webhook, a new secret, each setting once.
	os.Remove(left[0])
	if _, err := run("polar_oat_test"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(env)
	if len(f.products) != 4 || len(f.endpoints) != 1 || envValue(string(b), "POLAR_WEBHOOK_SECRET") == secret ||
		strings.Count(string(b), "POLAR_") != 4 || strings.Count(string(b), "BILLING_PACKS=") != 1 {
		t.Fatalf("run again: %d products, %d webhooks: %s", len(f.products), len(f.endpoints), b)
	}
}

// A server that can't sell a pack it shows, or can't check a webhook, doesn't start.
func TestPolarConfig(t *testing.T) {
	packs, _ := parsePacks("USD 5=5000")
	good := PolarConfig{Token: "polar_oat_test", WebhookSecret: polarTestSecret, Products: "usd-5=p"}
	if p, err := newPolar(good, packs); err != nil || p.api != PolarAPI {
		t.Fatalf("a good one: %v", err)
	}
	for name, edit := range map[string]func(*PolarConfig){
		"no secret":  func(c *PolarConfig) { c.WebhookSecret = "" },
		"no product": func(c *PolarConfig) { c.Products = "usd-10=p" },
		"bad list":   func(c *PolarConfig) { c.Products = "usd-5" },
		"plain http": func(c *PolarConfig) { c.API = "http://polar.example.com" },
	} {
		c := good
		edit(&c)
		if _, err := newPolar(c, packs); err == nil {
			t.Fatalf("%s: taken", name)
		}
	}
}
