package cp

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Buying credits (decision 0052). People buy packs of credits: prepaid
// compute, not money kept for them. A pack is paid for:
//   - by bank transfer (Raast, IBFT, JazzCash or Easypaisa into the
//     platform's account, BillingConfig.Bank): the dashboard shows the
//     account, the amount and a reference to write on the transfer; the
//     person says when they sent it, which emails the admins; an admin
//     confirms once the money is in. Nothing to sign up for, and it works in
//     Pakistan today.
//   - through a payment provider's checkout (paymentProvider; cards through
//     Polar, polar.go), once one is set up: its webhook is checked against the
//     provider's signature on the raw body, each event counts once, and a
//     payment that went through is fulfilled the same way.
//
// Paid: the pack's credits go to the person's ledger (kind purchase, with the
// payment's id, so no payment is credited twice) with the next receipt
// number, and a receipt is emailed. A refund takes them back (kind refund,
// once per payment); if they were spent, the balance goes below zero and the
// stop at zero applies. A request nobody paid expires after paymentExpiry.

const (
	// paymentExpiry: a payment nobody paid is cancelled after this long.
	paymentExpiry = 14 * 24 * time.Hour
	// checkoutExpiry is the same for a provider's page, which closes after a
	// day (Polar's).
	checkoutExpiry = 25 * time.Hour
	// maxWaitingPayments a person may have at once: enough to pick another
	// pack, too few to flood the admins' list.
	maxWaitingPayments = 3
	// maxCheckouts is how many times an hour a person may open a provider's page.
	maxCheckouts = 10
	// maxPackCredits is the largest pack an admin may sell.
	maxPackCredits = 100_000_000
)

// pack is something people can buy: credits for a price.
type pack struct {
	ID       string `json:"id"` // "pkr-1000"
	Credits  int64  `json:"credits"`
	Minor    int64  `json:"amount_minor"` // the price in hundredths: paisa, cents
	Currency string `json:"currency"`
	Label    string `json:"label"` // "PKR 1,000"
}

var packRe = regexp.MustCompile(`^([A-Z]{3})\s*([0-9]+(?:\.[0-9]{1,2})?)\s*=\s*([0-9][0-9_]*)$`)

// parsePacks reads BillingConfig.Packs: "PKR 1000=100000, PKR 5000=550000":
// a currency, a price and the credits it buys, separated by commas. Empty is
// none: nobody can buy credits.
func parsePacks(s string) ([]pack, error) {
	var out []pack
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		m := packRe.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("%q is not a pack such as \"PKR 1000=100000\" (a currency, a price, = the credits it buys)", part)
		}
		price, _ := strconv.ParseFloat(m[2], 64)
		credits, err := strconv.ParseInt(strings.ReplaceAll(m[3], "_", ""), 10, 64)
		if err != nil || credits <= 0 || credits > maxPackCredits || price <= 0 {
			return nil, fmt.Errorf("%q: the price must be above zero and the credits 1 to %d", part, maxPackCredits)
		}
		p := pack{Credits: credits, Minor: int64(math.Round(price * 100)), Currency: m[1]}
		p.ID = packID(p.Currency, p.Minor)
		p.Label = money(p.Currency, p.Minor)
		if seen[p.ID] {
			return nil, fmt.Errorf("two packs cost %s", p.Label)
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	return out, nil
}

// packID names a pack by its price: "pkr-1000", "usd-4-99".
func packID(currency string, minor int64) string {
	id := fmt.Sprintf("%s-%d", strings.ToLower(currency), minor/100)
	if cents := minor % 100; cents != 0 {
		id += fmt.Sprintf("-%02d", cents)
	}
	return id
}

// money is an amount as people read it: "PKR 1,000", "$4.99".
func money(currency string, minor int64) string {
	amount := creditWords(minor / 100 * 1000)
	if cents := minor % 100; cents != 0 {
		amount += fmt.Sprintf(".%02d", cents)
	}
	if currency == "USD" {
		return "$" + amount
	}
	return currency + " " + amount
}

// paymentProvider is a card or wallet checkout, registered in Server.providers
// by name once its account's keys are set: polar (polar.go).
type paymentProvider interface {
	// checkout starts paying for p and answers where to send the person, and
	// the provider's own id for the payment.
	checkout(ctx context.Context, p paymentRow, buyer account, back string) (url, ref string, err error)
	// event reads a webhook, checking its signature against the raw body; an
	// error means it is not the provider's.
	event(h http.Header, body []byte) (providerEvent, error)
}

// providerEvent is what a provider's webhook says.
type providerEvent struct {
	ID      string // the provider's id for the event: each is counted once
	Kind    string // paid, refunded (a refund or a chargeback), or "" for anything else
	Payment string // our payment's id, sent with the checkout
	Ref     string // the provider's id for the payment
	// Minor and Currency are what was paid in all, tax included.
	Minor    int64
	Currency string
}

type paymentRow struct {
	id, user, method, state, currency, reference, theirRef, providerRef, note string
	credits, minor, receipt, created, claimed, paid, ended                    int64
	email, name                                                               string
}

const paymentCols = `p.id, p.user_id, p.method, p.state, p.currency, p.reference, p.their_ref, p.provider_ref, p.note,
  p.credits, p.amount_minor, COALESCE(p.receipt_no, 0), p.created_at, p.claimed_at, p.paid_at, p.ended_at, COALESCE(u.email, ''), COALESCE(u.name, 'Deleted account')`

func scanPayment(row interface{ Scan(...any) error }) (paymentRow, error) {
	var p paymentRow
	err := row.Scan(&p.id, &p.user, &p.method, &p.state, &p.currency, &p.reference, &p.theirRef, &p.providerRef, &p.note,
		&p.credits, &p.minor, &p.receipt, &p.created, &p.claimed, &p.paid, &p.ended, &p.email, &p.name)
	return p, err
}

// paymentView is a payment on the dashboard.
type paymentView struct {
	ID        string `json:"id"`
	Method    string `json:"method"` // bank, or a provider's name
	State     string `json:"state"`  // waiting, paid, cancelled, expired or refunded
	Credits   int64  `json:"credits"`
	Amount    string `json:"amount"` // "PKR 1,000"
	Minor     int64  `json:"amount_minor"`
	Currency  string `json:"currency"`
	Reference string `json:"reference"`           // what a bank transfer says, to match it
	TheirRef  string `json:"their_ref,omitempty"` // the transfer's id, as the person gave it
	Receipt   string `json:"receipt,omitempty"`   // R-000012, once paid
	Note      string `json:"note,omitempty"`      // the admin's
	Created   int64  `json:"created"`
	Claimed   int64  `json:"claimed,omitempty"` // when they said they sent it
	Paid      int64  `json:"paid,omitempty"`
	Ended     int64  `json:"ended,omitempty"` // cancelled, expired or refunded
	// On the admin's list: whose.
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
}

func receiptNo(n int64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("R-%06d", n)
}

func (p paymentRow) view(withWho bool) paymentView {
	v := paymentView{ID: p.id, Method: p.method, State: p.state, Credits: p.credits, Amount: money(p.currency, p.minor), Minor: p.minor,
		Currency: p.currency, Reference: p.reference, TheirRef: p.theirRef, Receipt: receiptNo(p.receipt), Note: p.note,
		Created: p.created, Claimed: p.claimed, Paid: p.paid, Ended: p.ended}
	if withWho {
		v.Email, v.Name = p.email, p.name
	}
	return v
}

func (s *Server) payment(id string) (paymentRow, error) {
	return scanPayment(s.db.QueryRow(`SELECT `+paymentCols+` FROM payments p LEFT JOIN users u ON u.id = p.user_id WHERE p.id = ?`, id))
}

// bankLines is the platform's account as people should see it, one line each:
// BillingConfig.Bank with real line breaks, \n or | between lines.
func (s *Server) bankLines() []string {
	var out []string
	for _, l := range strings.FieldsFunc(strings.ReplaceAll(s.cfg.Billing.Bank, `\n`, "\n"), func(r rune) bool { return r == '\n' || r == '|' }) {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (s *Server) seller() string {
	if s.cfg.Billing.Seller != "" {
		return s.cfg.Billing.Seller
	}
	return "Meshly"
}

// payMethods are the ways to pay that are set up: bank first.
func (s *Server) payMethods() []string {
	out := []string{}
	if len(s.bankLines()) > 0 {
		out = append(out, "bank")
	}
	for name := range s.providers {
		out = append(out, name)
	}
	return out
}

// handlePayments: what can be bought, how, and the person's payments.
// GET /api/v1/payments
func (s *Server) handlePayments(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT `+paymentCols+` FROM payments p LEFT JOIN users u ON u.id = p.user_id
WHERE p.user_id = ? ORDER BY p.created_at DESC LIMIT 100`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	list := []paymentView{}
	for rows.Next() {
		if p, err := scanPayment(rows); err == nil {
			list = append(list, p.view(false))
		}
	}
	packs := s.packs
	if packs == nil || u.OrgID != "" { // inside an organization nothing is paid for
		packs = []pack{}
	}
	writeJSON(w, 200, map[string]any{"packs": packs, "methods": s.payMethods(), "bank": s.bankLines(), "seller": s.seller(), "payments": list})
}

// handleBuy starts buying a pack. POST /api/v1/payments {"pack": "pkr-1000",
// "method": "bank"}: a bank transfer answers the account, the amount and the
// reference to write on it; a provider answers where to pay (checkout_url).
func (s *Server) handleBuy(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Pack   string `json:"pack"`
		Method string `json:"method"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if u.OrgID != "" {
		fail(w, 400, "inside an organization nothing costs credits")
		return
	}
	var p *pack
	for i := range s.packs {
		if s.packs[i].ID == req.Pack {
			p = &s.packs[i]
		}
	}
	provider := s.providers[req.Method]
	switch {
	case p == nil:
		fail(w, 400, "no such pack")
		return
	case req.Method == "bank" && len(s.bankLines()) == 0, req.Method != "bank" && provider == nil:
		fail(w, 400, "that way to pay isn't set up here")
		return
	}
	now := nowMS()
	var waiting, opened int
	s.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE method = 'bank' AND state = 'waiting'), COUNT(*) FILTER (WHERE method != 'bank' AND created_at > ?)
FROM payments WHERE user_id = ?`, now-time.Hour.Milliseconds(), u.ID).Scan(&waiting, &opened)
	switch {
	case provider == nil && waiting >= maxWaitingPayments:
		fail(w, 409, fmt.Sprintf("you have %d payments waiting: finish or cancel one first", waiting))
		return
	case provider != nil && opened >= maxCheckouts:
		fail(w, 429, "you opened the payment page many times this hour: try again later")
		return
	case provider != nil:
		// They left the page opened before this one. If they pay there after
		// all, it still counts.
		s.db.Exec(`UPDATE payments SET state = 'cancelled', ended_at = ?, note = 'another payment was started' WHERE user_id = ? AND method = ? AND state = 'waiting'`,
			now, u.ID, req.Method)
	}
	id := newID("pay")
	var ref string
	for try := 0; ; try++ {
		ref = newPaymentReference()
		_, err := s.db.Exec(`INSERT INTO payments(id, user_id, method, state, credits, amount_minor, currency, reference, created_at)
VALUES (?,?,?,'waiting',?,?,?,?,?)`, id, u.ID, req.Method, p.Credits, p.Minor, p.Currency, ref, now)
		if err == nil {
			break
		}
		if try == 3 || !strings.Contains(err.Error(), "payments_reference") {
			fail(w, 500, err.Error())
			return
		}
	}
	row, err := s.payment(id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := map[string]any{"payment": row.view(false)}
	if provider != nil {
		url, pref, err := provider.checkout(r.Context(), row, u, s.dashboardURL()+"/credits")
		if err != nil {
			s.db.Exec(`UPDATE payments SET state = 'cancelled', ended_at = ?, note = ? WHERE id = ?`, now, "the checkout did not start", id)
			log.Printf("payments: %s checkout for %s: %v", req.Method, id, err)
			fail(w, 502, "the payment page could not be opened: try again in a minute")
			return
		}
		s.db.Exec(`UPDATE payments SET provider_ref = ? WHERE id = ?`, pref, id)
		out["checkout_url"] = url
	} else {
		out["bank"] = s.bankLines()
	}
	writeJSON(w, 201, out)
}

// newPaymentReference is what a person writes on a transfer: MSH-7Q2K9C,
// without letters and digits that look alike.
func newPaymentReference() string {
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "MSH-" + string(b)
}

// ownPayment is one of the person's own payments, or a 404.
func (s *Server) ownPayment(w http.ResponseWriter, r *http.Request, u account) (paymentRow, bool) {
	p, err := s.payment(r.PathValue("id"))
	if err != nil || p.user != u.ID {
		fail(w, 404, "no such payment")
		return p, false
	}
	return p, true
}

// handleClaimPayment: the person says they sent a bank transfer, with the
// transfer's id if they have one; the admins get an email to check for it.
// PUT /api/v1/payments/{id} {"their_ref": "FT2412260042"}
func (s *Server) handleClaimPayment(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		TheirRef string `json:"their_ref"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	p, ok := s.ownPayment(w, r, u)
	if !ok {
		return
	}
	ref := strings.TrimSpace(req.TheirRef)
	switch {
	case p.method != "bank":
		fail(w, 400, "only a bank transfer is told by hand")
		return
	case p.state != "waiting":
		fail(w, 409, "this payment is "+p.state)
		return
	case len(ref) > 100:
		fail(w, 400, "the transfer's id is at most 100 characters")
		return
	}
	now := nowMS()
	s.db.Exec(`UPDATE payments SET their_ref = ?, claimed_at = CASE WHEN claimed_at = 0 THEN ? ELSE claimed_at END WHERE id = ?`, ref, now, p.id)
	if p.claimed == 0 {
		p.theirRef = ref
		s.mailAdmins(func(name string) mailParts {
			lines := []string{greeting(name),
				fmt.Sprintf("%s (%s) says they sent %s by bank transfer for %s credits, with the reference %s.", u.Name, u.Email, money(p.currency, p.minor), creditWords(p.credits*1000), p.reference)}
			if ref != "" {
				lines = append(lines, "The transfer's id, as they gave it: "+ref+".")
			}
			lines = append(lines, "Once the money is in the account, confirm it on the Payments page and their credits are added at once.")
			return mailParts{Heading: "A bank transfer to check", Lines: lines, Button: "Open Payments", Link: s.dashboardURL() + "/admin/payments"}
		}, "payment-claimed", "A Meshly payment to check: "+p.reference)
	}
	p, _ = s.payment(p.id)
	writeJSON(w, 200, p.view(false))
}

// handleCancelPayment: the person drops a payment they haven't made.
// DELETE /api/v1/payments/{id}
func (s *Server) handleCancelPayment(w http.ResponseWriter, r *http.Request, u account) {
	p, ok := s.ownPayment(w, r, u)
	if !ok {
		return
	}
	res, _ := s.db.Exec(`UPDATE payments SET state = 'cancelled', ended_at = ? WHERE id = ? AND state = 'waiting'`, nowMS(), p.id)
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 409, "this payment is "+p.state)
		return
	}
	w.WriteHeader(204)
}

// handleAdminPayments: everyone's payments, the ones to check first.
// GET /api/v1/admin/payments?state=waiting
func (s *Server) handleAdminPayments(w http.ResponseWriter, r *http.Request, _ account) {
	q, args := ``, []any{}
	if st := r.URL.Query().Get("state"); st != "" && st != "all" {
		q, args = ` WHERE p.state = ?`, append(args, st)
	}
	rows, err := s.db.Query(`SELECT `+paymentCols+` FROM payments p LEFT JOIN users u ON u.id = p.user_id`+q+`
ORDER BY p.state = 'waiting' DESC, p.claimed_at > 0 DESC, p.created_at DESC LIMIT 500`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []paymentView{}
	for rows.Next() {
		if p, err := scanPayment(rows); err == nil {
			out = append(out, p.view(true))
		}
	}
	writeJSON(w, 200, out)
}

// handlePaymentAction: the admin confirms a payment that came in, cancels one
// that never will, or refunds one. POST /api/v1/admin/payments/{id}/{action}
// {"note": "in the account on 26 Dec"}
func (s *Server) handlePaymentAction(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Note string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	note := strings.TrimSpace(req.Note)
	if len(note) > 200 {
		fail(w, 400, "a note is at most 200 characters")
		return
	}
	id := r.PathValue("id")
	var err error
	switch r.PathValue("action") {
	case "confirm":
		_, err = s.markPaid(id, u.ID, note, "")
	case "cancel":
		var res sql.Result
		if res, err = s.db.Exec(`UPDATE payments SET state = 'cancelled', ended_at = ?, note = ?, by_user = ? WHERE id = ? AND state = 'waiting'`,
			nowMS(), note, u.ID, id); err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				err = errPaymentState
			}
		}
	case "refund":
		if note == "" {
			fail(w, 400, "say why: the person sees it")
			return
		}
		// Only the provider can send the money back; its webhook then takes the
		// credits. Taking them here would leave the buyer with neither.
		if p, err := s.payment(id); err == nil && p.method != "bank" {
			fail(w, 400, "refund it on "+methodWords(p.method)+"'s site: the credits go back by themselves once it has")
			return
		}
		_, err = s.refundPayment(id, u.ID, note)
	default:
		fail(w, 404, "no such action")
		return
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "no such payment")
		return
	case errors.Is(err, errPaymentState):
		p, _ := s.payment(id)
		fail(w, 409, "this payment is "+p.state)
		return
	case err != nil:
		fail(w, 500, err.Error())
		return
	}
	p, _ := s.payment(id)
	writeJSON(w, 200, p.view(true))
}

var errPaymentState = errors.New("not in a state for that")

// markPaid fulfils a payment, once: its credits go to the person's ledger
// with the next receipt number, and a receipt is emailed. A payment nobody
// had paid yet, or one cancelled or expired meanwhile, can be paid (the money
// came); a paid or refunded one can't again. by is the admin who confirmed it,
// or "" for a provider's webhook (ref: the provider's id for the payment). It
// reports whether this call paid it.
func (s *Server) markPaid(id, by, note, ref string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	p, err := scanPayment(tx.QueryRow(`SELECT `+paymentCols+` FROM payments p LEFT JOIN users u ON u.id = p.user_id WHERE p.id = ? FOR UPDATE OF p`, id))
	if err != nil {
		return false, err
	}
	if p.state == "paid" || p.state == "refunded" {
		return false, errPaymentState
	}
	now := nowMS()
	if err := tx.QueryRow(`SELECT nextval('payment_receipts')`).Scan(&p.receipt); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE payments SET state = 'paid', receipt_no = ?, paid_at = ?, ended_at = 0, by_user = ?, note = ?,
  provider_ref = CASE WHEN ? = '' THEN provider_ref ELSE ? END WHERE id = ?`, p.receipt, now, by, note, ref, ref, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, payment_id, by_user, at) VALUES (?,?,?,'purchase',?,?,?)`,
		p.user, p.credits*1000, fmt.Sprintf("bought %s credits (receipt %s)", creditWords(p.credits*1000), receiptNo(p.receipt)), id, by, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	p.state, p.paid = "paid", now
	log.Printf("payments: %s paid: %s for %d credits, receipt %s", id, money(p.currency, p.minor), p.credits, receiptNo(p.receipt))
	s.kickBilling() // what was held for want of credits comes back
	s.sendMail(s.receiptMail(p))
	return true, nil
}

// refundPayment takes a paid payment's credits back, once, saying why; the
// money itself goes back by hand (a bank transfer) or through the provider.
// It reports whether this call refunded it.
func (s *Server) refundPayment(id, by, note string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	p, err := scanPayment(tx.QueryRow(`SELECT `+paymentCols+` FROM payments p LEFT JOIN users u ON u.id = p.user_id WHERE p.id = ? FOR UPDATE OF p`, id))
	if err != nil {
		return false, err
	}
	if p.state != "paid" {
		return false, errPaymentState
	}
	now := nowMS()
	if _, err := tx.Exec(`UPDATE payments SET state = 'refunded', ended_at = ?, by_user = ?, note = ? WHERE id = ?`, now, by, note, id); err != nil {
		return false, err
	}
	why := fmt.Sprintf("refund of receipt %s", receiptNo(p.receipt))
	if note != "" {
		why += ": " + note
	}
	if _, err := tx.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, payment_id, by_user, at) VALUES (?,?,?,'refund',?,?,?)`,
		p.user, -p.credits*1000, why, id, by, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	log.Printf("payments: %s refunded (%s)", id, note)
	s.kickBilling() // spent credits taken back may leave nothing: the stop at zero
	lines := []string{greeting(p.name),
		fmt.Sprintf("Your payment of %s (receipt %s) has been refunded, and its %s credits taken back from your account.", money(p.currency, p.minor), receiptNo(p.receipt), creditWords(p.credits*1000))}
	if note != "" {
		lines = append(lines, "Why: "+note)
	}
	parts := mailParts{Heading: "Your payment was refunded", Lines: lines, Button: "Open Credits", Link: s.dashboardURL() + "/credits", Site: s.site()}
	html, text := parts.render()
	s.sendMail(mail{ID: newID("pm"), To: p.email, Subject: "Your Meshly payment " + receiptNo(p.receipt) + " was refunded", Text: text, HTML: html, Kind: "payment-refund"})
	return true, nil
}

// methodWords is a way to pay as a sentence has it.
func methodWords(method string) string {
	if method == "" {
		return ""
	}
	return strings.ToUpper(method[:1]) + method[1:]
}

func (s *Server) receiptMail(p paymentRow) mail {
	seller, price, how := s.seller(), money(p.currency, p.minor), "bank transfer, reference "+p.reference
	if p.method != "bank" {
		// The provider is the seller: it adds the tax and sends its own receipt.
		name := methodWords(p.method)
		seller, price, how = name+", for "+seller, price+" before tax", "card. "+name+" emails you its own receipt, with the tax if there was any"
	}
	lines := []string{greeting(p.name), "Thanks for your payment: your credits are in your account now. This is your receipt.",
		"Receipt: " + receiptNo(p.receipt),
		"Date: " + time.UnixMilli(p.paid).UTC().Format("2 January 2006"),
		"Sold by: " + seller,
		fmt.Sprintf("Bought by: %s (%s)", p.name, p.email),
		fmt.Sprintf("%s credits: %s", creditWords(p.credits*1000), price),
		"Paid by: " + how}
	parts := mailParts{Heading: "Your receipt", Lines: lines, Button: "Open Credits", Link: s.dashboardURL() + "/credits", Site: s.site(),
		Small: []string{"Credits pay for apps, VPSs and sandboxes on Meshly by the minute."}}
	html, text := parts.render()
	return mail{ID: newID("pm"), To: p.email, Subject: "Your Meshly receipt " + receiptNo(p.receipt), Text: text, HTML: html, Kind: "payment-receipt"}
}

// mailAdmins emails every platform admin, each greeted by name.
func (s *Server) mailAdmins(parts func(name string) mailParts, kind, subject string) {
	rows, err := s.db.Query(`SELECT email, name FROM users WHERE is_admin`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var email, name string
		rows.Scan(&email, &name)
		p := parts(name)
		p.Site = s.site()
		html, text := p.render()
		s.sendMail(mail{ID: newID("pm"), To: email, Subject: subject, Text: text, HTML: html, Kind: kind})
	}
}

// expirePayments ends payments nobody made in time.
func (s *Server) expirePayments(now int64) {
	s.db.Exec(`UPDATE payments SET state = 'expired', ended_at = ? WHERE state = 'waiting' AND created_at < CASE WHEN method = 'bank' THEN ?::bigint ELSE ?::bigint END`,
		now, now-paymentExpiry.Milliseconds(), now-checkoutExpiry.Milliseconds())
}

// handlePaymentWebhook: a payment provider says what happened. The body is
// checked against the provider's signature before anything is believed; an
// event is acted on once, and acting twice changes nothing anyway (markPaid
// and refundPayment are once per payment). POST /api/v1/payments/webhook/{provider}
func (s *Server) handlePaymentWebhook(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("provider")
	provider := s.providers[name]
	if provider == nil {
		fail(w, 404, "no such payment provider")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		fail(w, 400, "bad request body")
		return
	}
	ev, err := provider.event(r.Header, body)
	if err != nil {
		log.Printf("payments: a %s webhook refused: %v", name, err)
		fail(w, 401, "not signed by the provider")
		return
	}
	var seen bool
	s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM payment_events WHERE provider = ? AND event_id = ?)`, name, ev.ID).Scan(&seen)
	if seen || ev.ID == "" {
		w.WriteHeader(200)
		return
	}
	switch ev.Kind {
	case "paid":
		var p paymentRow
		if p, err = s.payment(ev.Payment); err != nil {
			break
		}
		if ev.Minor < p.minor || ev.Currency != p.currency {
			// Not the price asked: no credits, and someone has to look.
			s.oddPayment(p, name, ev)
			break
		}
		_, err = s.markPaid(ev.Payment, "", "", ev.Ref)
	case "refunded":
		if _, err = s.refundPayment(ev.Payment, "", "refunded through "+methodWords(name)); errors.Is(err, errPaymentState) {
			// Told before the payment itself was: taking this one as done would
			// let that one give credits for money that went back.
			if p, perr := s.payment(ev.Payment); perr == nil && p.state != "refunded" {
				fail(w, 503, "that payment isn't known as paid yet: send this again")
				return
			}
		}
	}
	switch {
	case errors.Is(err, errPaymentState), errors.Is(err, sql.ErrNoRows):
		log.Printf("payments: %s event %s (%s) for %q changed nothing: %v", name, ev.ID, ev.Kind, ev.Payment, err)
	case err != nil:
		fail(w, 500, err.Error()) // the provider sends it again
		return
	}
	s.db.Exec(`INSERT INTO payment_events(provider, event_id, at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, name, ev.ID, nowMS())
	w.WriteHeader(200)
}

// oddPayment tells the admins of a provider's payment that isn't the price
// asked. Its credits wait for them: Confirm on the Payments page gives them.
func (s *Server) oddPayment(p paymentRow, provider string, ev providerEvent) {
	got, want := money(ev.Currency, ev.Minor), money(p.currency, p.minor)
	log.Printf("payments: %s says %s was paid for %s, which costs %s: no credits given", provider, got, p.id, want)
	s.mailAdmins(func(name string) mailParts {
		return mailParts{Heading: "A payment to check", Lines: []string{greeting(name),
			fmt.Sprintf("%s says %s (%s) paid %s for %s credits, which cost %s. No credits were given.", methodWords(provider), p.name, p.email, got, creditWords(p.credits*1000), want),
			"Its order there is " + ev.Ref + ". Refund it there, or confirm it on the Payments page to give the credits."},
			Button: "Open Payments", Link: s.dashboardURL() + "/admin/payments"}
	}, "payment-odd", "A Meshly payment to check: "+p.reference)
}
