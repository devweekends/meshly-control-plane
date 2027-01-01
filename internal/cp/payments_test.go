package cp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// Buying credits (decision 0052): packs, a bank transfer an admin confirms,
// receipts, refunds, and a provider's webhook.

func TestParsePacks(t *testing.T) {
	ps, err := parsePacks(" PKR 1000=100000, PKR 5000=550_000,USD 4.99=2000 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []pack{
		{ID: "pkr-1000", Credits: 100_000, Minor: 100_000, Currency: "PKR", Label: "PKR 1,000"},
		{ID: "pkr-5000", Credits: 550_000, Minor: 500_000, Currency: "PKR", Label: "PKR 5,000"},
		{ID: "usd-4-99", Credits: 2000, Minor: 499, Currency: "USD", Label: "$4.99"},
	}
	if len(ps) != len(want) {
		t.Fatalf("packs: %+v", ps)
	}
	for i := range want {
		if ps[i] != want[i] {
			t.Fatalf("pack %d: %+v, want %+v", i, ps[i], want[i])
		}
	}
	if ps, err := parsePacks(""); err != nil || len(ps) != 0 {
		t.Fatalf("none: %+v %v", ps, err)
	}
	for _, bad := range []string{"1000=5", "PKR=5", "PKR 0=5", "PKR 10=0", "pkr 10=5", "PKR 10=5,PKR 10.00=6", "PKR 10=200000000", "PKR 1.234=5"} {
		if _, err := parsePacks(bad); err == nil {
			t.Fatalf("%q was taken", bad)
		}
	}
}

func payConfig(c *Config) {
	c.Billing.Packs = "PKR 1000=100000, PKR 5000=550000"
	c.Billing.Bank = "Meezan Bank|Title: Meshly|IBAN: PK00 TEST 0000"
}

type payments struct {
	Packs    []pack        `json:"packs"`
	Methods  []string      `json:"methods"`
	Bank     []string      `json:"bank"`
	Payments []paymentView `json:"payments"`
}

type bought struct {
	Payment     paymentView `json:"payment"`
	Bank        []string    `json:"bank"`
	CheckoutURL string      `json:"checkout_url"`
}

func TestBuyCreditsByBankTransfer(t *testing.T) {
	s, base, mails := withMail(t, payConfig)
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	carol, dave := newWeb(t, base), newWeb(t, base)
	c := welcomed(t, s, carol, "carol@example.com", roleConsumer)
	welcomed(t, s, dave, "dave@example.com", roleConsumer)

	var ps payments
	if code := carol.do("GET", "/api/v1/payments", nil, &ps); code != 200 || len(ps.Packs) != 2 || len(ps.Methods) != 1 || ps.Methods[0] != "bank" ||
		len(ps.Bank) != 3 || ps.Bank[2] != "IBAN: PK00 TEST 0000" || len(ps.Payments) != 0 {
		t.Fatalf("what can be bought: %d %+v", code, ps)
	}
	for _, bad := range []map[string]string{{"pack": "pkr-999", "method": "bank"}, {"pack": "pkr-1000", "method": "card"}} {
		if code := carol.do("POST", "/api/v1/payments", bad, nil); code != 400 {
			t.Fatalf("%v: %d", bad, code)
		}
	}
	var b bought
	if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-1000", "method": "bank"}, &b); code != 201 ||
		b.Payment.State != "waiting" || !strings.HasPrefix(b.Payment.Reference, "MSH-") || len(b.Payment.Reference) != 10 ||
		b.Payment.Amount != "PKR 1,000" || b.Payment.Credits != 100_000 || len(b.Bank) != 3 {
		t.Fatalf("buy: %d %+v", code, b)
	}
	pay := b.Payment
	// At most three waiting at once.
	var extra []string
	for i := 0; i < 2; i++ {
		var more bought
		carol.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-5000", "method": "bank"}, &more)
		extra = append(extra, more.Payment.ID)
	}
	if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-5000", "method": "bank"}, nil); code != 409 {
		t.Fatalf("a fourth waiting payment: %d", code)
	}
	if code := carol.do("DELETE", "/api/v1/payments/"+extra[0], nil, nil); code != 204 {
		t.Fatalf("cancel her own: %d", code)
	}
	if code := carol.do("DELETE", "/api/v1/payments/"+extra[0], nil, nil); code != 409 {
		t.Fatalf("cancel it twice: %d", code)
	}

	// She says she sent it: the admins hear, once.
	if code := dave.do("PUT", "/api/v1/payments/"+pay.ID, map[string]string{"their_ref": "FT1"}, nil); code != 404 {
		t.Fatalf("dave tells about carol's payment: %d", code)
	}
	var claimed paymentView
	if code := carol.do("PUT", "/api/v1/payments/"+pay.ID, map[string]string{"their_ref": " FT2412260042 "}, &claimed); code != 200 ||
		claimed.TheirRef != "FT2412260042" || claimed.Claimed == 0 {
		t.Fatalf("claim: %d %+v", code, claimed)
	}
	m := mails.next(t, "payment-claimed")
	if m.To != "admin@example.com" || !strings.Contains(m.Text, pay.Reference) || !strings.Contains(m.Text, "FT2412260042") || !strings.Contains(m.Text, "PKR 1,000") {
		t.Fatalf("the admins' email: %s %s", m.To, m.Text)
	}
	carol.do("PUT", "/api/v1/payments/"+pay.ID, map[string]string{"their_ref": "FT2412260042"}, nil)
	mails.none(t, "told twice")

	// The admin's list: waiting first, with whose; nobody else's.
	if code := carol.do("GET", "/api/v1/admin/payments", nil, nil); code != 403 {
		t.Fatalf("carol lists every payment: %d", code)
	}
	var list []paymentView
	if code := admin.do("GET", "/api/v1/admin/payments?state=waiting", nil, &list); code != 200 || len(list) != 2 || list[0].ID != pay.ID || list[0].Email != "carol@example.com" {
		t.Fatalf("waiting: %d %+v", code, list)
	}

	// The money is in: credits and a receipt.
	if code := carol.do("POST", "/api/v1/admin/payments/"+pay.ID+"/confirm", map[string]string{}, nil); code != 403 {
		t.Fatalf("carol confirms her own: %d", code)
	}
	var paid paymentView
	if code := admin.do("POST", "/api/v1/admin/payments/"+pay.ID+"/confirm", map[string]string{"note": "in the account"}, &paid); code != 200 ||
		paid.State != "paid" || paid.Receipt != "R-000001" || paid.Paid == 0 {
		t.Fatalf("confirm: %d %+v", code, paid)
	}
	r := mails.next(t, "payment-receipt")
	if r.To != "carol@example.com" || !strings.Contains(r.Text, "R-000001") || !strings.Contains(r.Text, "100,000 credits: PKR 1,000") || !strings.Contains(r.Text, pay.Reference) {
		t.Fatalf("the receipt: %s", r.Text)
	}
	if kept, sum := balances(t, s, c.ID); kept != sum || kept != welcomeMC+100_000_000 {
		t.Fatalf("after buying: kept %d, ledger %d", kept, sum)
	}
	if code := admin.do("POST", "/api/v1/admin/payments/"+pay.ID+"/confirm", map[string]string{}, nil); code != 409 {
		t.Fatalf("confirm twice: %d", code)
	}
	var hist struct {
		Ledger []ledgerEntry `json:"ledger"`
	}
	carol.do("GET", "/api/v1/credits", nil, &hist)
	if hist.Ledger[0].Kind != "purchase" || hist.Ledger[0].Delta != 100_000 || hist.Ledger[0].Reason != "bought 100,000 credits (receipt R-000001)" {
		t.Fatalf("her history: %+v", hist.Ledger[0])
	}

	// A refund takes them back, once, and says why.
	if code := admin.do("POST", "/api/v1/admin/payments/"+pay.ID+"/refund", map[string]string{}, nil); code != 400 {
		t.Fatalf("a refund without a reason: %d", code)
	}
	var refunded paymentView
	if code := admin.do("POST", "/api/v1/admin/payments/"+pay.ID+"/refund", map[string]string{"note": "sent twice"}, &refunded); code != 200 || refunded.State != "refunded" {
		t.Fatalf("refund: %d %+v", code, refunded)
	}
	if f := mails.next(t, "payment-refund"); !strings.Contains(f.Text, "sent twice") {
		t.Fatalf("the refund email: %s", f.Text)
	}
	if code := admin.do("POST", "/api/v1/admin/payments/"+pay.ID+"/refund", map[string]string{"note": "again"}, nil); code != 409 {
		t.Fatalf("refund twice: %d", code)
	}
	if kept, _ := balances(t, s, c.ID); kept != welcomeMC {
		t.Fatalf("after the refund: %d", kept)
	}

	// One that never comes is cancelled by the admin, or expires.
	if code := admin.do("POST", "/api/v1/admin/payments/"+extra[1]+"/cancel", map[string]string{"note": "never came"}, nil); code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	var late bought
	carol.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-1000", "method": "bank"}, &late)
	s.db.Exec(`UPDATE payments SET created_at = created_at - ? WHERE id = ?`, paymentExpiry.Milliseconds()+1000, late.Payment.ID)
	s.billingOnce(nowMS())
	if p, _ := s.payment(late.Payment.ID); p.state != "expired" {
		t.Fatalf("an old waiting payment: %s", p.state)
	}
	// The money came after all: it is still confirmed.
	if code := admin.do("POST", "/api/v1/admin/payments/"+late.Payment.ID+"/confirm", map[string]string{}, &paid); code != 200 || paid.Receipt != "R-000002" {
		t.Fatalf("a late payment: %d %+v", code, paid)
	}
	mails.next(t, "payment-receipt")

	// Inside an organization nothing is bought.
	org := newWeb(t, base)
	signup(t, org, "erin@example.com", roleConsumer, "create:Acme")
	if code := org.do("GET", "/api/v1/payments", nil, &ps); code != 200 || len(ps.Packs) != 0 {
		t.Fatalf("an organization's member: %d %+v", code, ps)
	}
	if code := org.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-1000", "method": "bank"}, nil); code != 400 {
		t.Fatalf("an organization's member buys: %d", code)
	}
}

// testPay is a payment provider for tests: its webhooks are signed with an
// HMAC of the body.
type testPay struct{ secret string }

func (p testPay) checkout(_ context.Context, pay paymentRow, _ account, _ string) (string, string, error) {
	return "https://pay.test/c/" + pay.id, "ch_" + pay.id, nil
}

func (p testPay) event(h http.Header, body []byte) (providerEvent, error) {
	mac := hmac.New(sha256.New, []byte(p.secret))
	mac.Write(body)
	if !hmac.Equal([]byte(h.Get("X-Test-Signature")), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return providerEvent{}, errors.New("bad signature")
	}
	var ev struct {
		ID, Type, Payment, Ref, Currency string
		Minor                            int64 `json:",string"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return providerEvent{}, err
	}
	return providerEvent{ID: ev.ID, Kind: ev.Type, Payment: ev.Payment, Ref: ev.Ref, Minor: ev.Minor, Currency: ev.Currency}, nil
}

func TestPaymentProviderWebhooks(t *testing.T) {
	s, base, mails := withMail(t, payConfig)
	s.providers = map[string]paymentProvider{"testpay": testPay{secret: "whsec"}}
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	carol := newWeb(t, base)
	c := welcomed(t, s, carol, "carol@example.com", roleConsumer)

	var b bought
	if code := carol.do("POST", "/api/v1/payments", map[string]string{"pack": "pkr-5000", "method": "testpay"}, &b); code != 201 ||
		b.CheckoutURL != "https://pay.test/c/"+b.Payment.ID || b.Payment.Method != "testpay" {
		t.Fatalf("checkout: %d %+v", code, b)
	}
	if code := carol.do("PUT", "/api/v1/payments/"+b.Payment.ID, map[string]string{"their_ref": "x"}, nil); code != 400 {
		t.Fatalf("a provider's payment told by hand: %d", code)
	}
	hook := func(provider string, ev map[string]string, secret string) int {
		t.Helper()
		body, _ := json.Marshal(ev)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req, _ := http.NewRequest("POST", base+"/api/v1/payments/webhook/"+provider, bytes.NewReader(body))
		req.Header.Set("X-Test-Signature", hex.EncodeToString(mac.Sum(nil)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	paidEv := map[string]string{"id": "evt_1", "type": "paid", "payment": b.Payment.ID, "ref": "ch_x", "minor": "500000", "currency": "PKR"}
	if code := hook("testpay", paidEv, "wrong"); code != 401 {
		t.Fatalf("a forged webhook: %d", code)
	}
	if code := hook("nopay", paidEv, "whsec"); code != 404 {
		t.Fatalf("an unknown provider: %d", code)
	}
	if kept, _ := balances(t, s, c.ID); kept != welcomeMC {
		t.Fatalf("credited by a forged webhook: %d", kept)
	}
	// Paid: credited once, however often it is told.
	for i := 0; i < 2; i++ {
		if code := hook("testpay", paidEv, "whsec"); code != 200 {
			t.Fatalf("the paid webhook: %d", code)
		}
	}
	if code := hook("testpay", map[string]string{"id": "evt_2", "type": "paid", "payment": b.Payment.ID, "minor": "500000", "currency": "PKR"}, "whsec"); code != 200 {
		t.Fatalf("another event for the same payment: %d", code)
	}
	if kept, sum := balances(t, s, c.ID); kept != sum || kept != welcomeMC+550_000_000 {
		t.Fatalf("after the webhook: kept %d, ledger %d", kept, sum)
	}
	mails.next(t, "payment-receipt")
	mails.none(t, "one payment, one receipt")
	if p, _ := s.payment(b.Payment.ID); p.state != "paid" || p.providerRef != "ch_x" {
		t.Fatalf("the payment: %+v", p)
	}
	// Refunded at the provider (or charged back): the credits go back.
	if code := hook("testpay", map[string]string{"id": "evt_3", "type": "refunded", "payment": b.Payment.ID}, "whsec"); code != 200 {
		t.Fatalf("the refund webhook: %d", code)
	}
	if kept, _ := balances(t, s, c.ID); kept != welcomeMC {
		t.Fatalf("after the refund: %d", kept)
	}
	// Events about nothing we know are answered, so they aren't sent again.
	if code := hook("testpay", map[string]string{"id": "evt_4", "type": "paid", "payment": "pay-nobody"}, "whsec"); code != 200 {
		t.Fatalf("an unknown payment: %d", code)
	}
}
