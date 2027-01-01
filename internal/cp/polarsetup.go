package cp

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// "controlplane polar-setup" makes what selling credits by card needs on
// Polar: a product for each pack, and the webhook that says what was paid. It
// then writes the settings into the server's environment file. Running it
// again is safe: it finds its products, and gives the webhook a new secret.

// defaultPacks is 1,000 credits to the dollar, what the prices are set for.
const defaultPacks = "USD 5=5000,USD 10=10000,USD 25=25000,USD 50=50000"

// polarPackKey is the metadata that ties a product to its pack.
const polarPackKey = "meshly_pack"

type polarProduct struct {
	ID         string         `json:"id"`
	IsArchived bool           `json:"is_archived"`
	Metadata   map[string]any `json:"metadata"`
	Prices     []struct {
		AmountType string `json:"amount_type"`
		Amount     int64  `json:"price_amount"`
		Currency   string `json:"price_currency"`
	} `json:"prices"`
}

// PolarSetup runs the command. The token comes on in, never as an argument:
// arguments show in the process list and in the shell's history.
func PolarSetup(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("polar-setup", flag.ContinueOnError)
	fs.SetOutput(out)
	env := fs.String("env", "/etc/meshly/meshly.env", "the server's settings, where PUBLIC_URL is read and the new ones are written")
	sell := fs.String("packs", defaultPacks, "what to sell: a price and the credits it buys")
	api := fs.String("api", PolarAPI, "Polar's address; its sandbox, for development only, is "+PolarSandboxAPI)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	packs, err := parsePacks(*sell)
	if err != nil {
		return err
	}
	if len(packs) == 0 {
		return errors.New("-packs is empty: nothing to sell")
	}
	old, err := os.ReadFile(*env)
	if err != nil {
		return err
	}
	site := strings.TrimSuffix(envValue(string(old), "PUBLIC_URL"), "/")
	if !strings.HasPrefix(site, "https://") && *api == PolarAPI {
		return fmt.Errorf("PUBLIC_URL in %s is %q: Polar's webhooks need an https address", *env, site)
	}
	line, _ := bufio.NewReader(in).ReadString('\n')
	token := strings.TrimSpace(line)
	if !strings.HasPrefix(token, "polar_oat_") || strings.ContainsAny(token, " \t\"'\\") {
		return errors.New("that is not an organization access token (polar_oat_...)")
	}
	c, err := newPolarClient(*api, token)
	if err != nil {
		return err
	}

	products, err := c.packProducts(ctx, packs, out)
	if err != nil {
		return err
	}
	// Opening a page for each shows the token may, and that the price is right.
	for i, k := range packs {
		var page struct {
			Amount   int64  `json:"amount"`
			Currency string `json:"currency"`
		}
		if err := c.call(ctx, "POST", "/v1/checkouts/", map[string]any{"products": []string{products[i]}, "currency": strings.ToLower(k.Currency), "allow_discount_codes": false}, &page); err != nil {
			return err
		}
		if page.Amount != k.Minor || !strings.EqualFold(page.Currency, k.Currency) {
			return fmt.Errorf("polar asks %s for the pack that costs %s", money(strings.ToUpper(page.Currency), page.Amount), k.Label)
		}
	}
	secret, err := c.webhook(ctx, site+"/api/v1/payments/webhook/polar", out)
	if err != nil {
		return err
	}

	var ids []string
	for i, k := range packs {
		ids = append(ids, k.ID+"="+products[i])
	}
	set := [][2]string{{"BILLING_PACKS", *sell}, {"POLAR_ACCESS_TOKEN", token}, {"POLAR_WEBHOOK_SECRET", secret}, {"POLAR_PRODUCTS", strings.Join(ids, ",")}, {"POLAR_API", ""}}
	if *api != PolarAPI {
		set[4][1] = *api
	}
	// What the server will read when it starts: better refused here than there.
	if _, err := newPolar(PolarConfig{API: *api, Token: token, WebhookSecret: secret, Products: set[3][1]}, packs); err != nil {
		return err
	}
	if was := envValue(string(old), "BILLING_PACKS"); was != "" && was != *sell {
		fmt.Fprintf(out, "On sale until now: %s\n", was)
	}
	backup, err := writeEnv(*env, old, set)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Written to %s (the old file is %s).\n", *env, backup)
	if *api != PolarAPI {
		fmt.Fprintln(out, "This is not the real Polar: test cards pay, and the credits are real. Never use it on a server people use.")
	}
	fmt.Fprintln(out, "Restart the control plane to start selling: sudo systemctl restart meshly-cp")
	return nil
}

// packProducts finds each pack's product, or makes it.
func (c *polarClient) packProducts(ctx context.Context, packs []pack, out io.Writer) ([]string, error) {
	var have []polarProduct
	for page := 1; ; page++ {
		var got struct {
			Items      []polarProduct `json:"items"`
			Pagination struct {
				MaxPage int `json:"max_page"`
			} `json:"pagination"`
		}
		if err := c.call(ctx, "GET", fmt.Sprintf("/v1/products/?is_archived=false&limit=100&page=%d", page), nil, &got); err != nil {
			return nil, err
		}
		have = append(have, got.Items...)
		if page >= got.Pagination.MaxPage {
			break
		}
	}
	var ids []string
	for _, k := range packs {
		tag := fmt.Sprintf("%s=%d", k.ID, k.Credits)
		id := ""
		for _, p := range have {
			if p.Metadata[polarPackKey] == tag && !p.IsArchived && len(p.Prices) == 1 && p.Prices[0].AmountType == "fixed" &&
				p.Prices[0].Amount == k.Minor && strings.EqualFold(p.Prices[0].Currency, k.Currency) {
				id = p.ID
			}
		}
		did := "found"
		if id == "" {
			did = "made"
			credits := creditWords(k.Credits * 1000)
			var made polarProduct
			if err := c.call(ctx, "POST", "/v1/products/", map[string]any{
				"name":        "Meshly credits: " + credits,
				"description": credits + " credits for your Meshly account. They pay for the apps, VPSs and sandboxes you run, by the minute.",
				// private: sold only through the Credits page, which says whose they are.
				"visibility": "private",
				"prices":     []map[string]any{{"amount_type": "fixed", "price_amount": k.Minor, "price_currency": strings.ToLower(k.Currency)}},
				"metadata":   map[string]string{polarPackKey: tag},
			}, &made); err != nil {
				return nil, err
			}
			if id = made.ID; id == "" {
				return nil, errors.New("polar made a product without an id")
			}
		}
		fmt.Fprintf(out, "%-8s %s credits: product %s\n", k.Label, creditWords(k.Credits*1000), did)
		ids = append(ids, id)
	}
	return ids, nil
}

// webhook makes the endpoint at url, or takes over the one there, and answers
// its secret, which Polar shows only when it is new.
func (c *polarClient) webhook(ctx context.Context, url string, out io.Writer) (string, error) {
	type endpoint struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	var got struct {
		Items []endpoint `json:"items"`
	}
	if err := c.call(ctx, "GET", "/v1/webhooks/endpoints?limit=100", nil, &got); err != nil {
		return "", err
	}
	events := []string{"order.paid", "order.refunded"}
	for _, e := range got.Items {
		if e.URL != url {
			continue
		}
		if err := c.call(ctx, "PATCH", "/v1/webhooks/endpoints/"+e.ID, map[string]any{"events": events, "api_version": polarVersion, "format": "raw", "enabled": true}, nil); err != nil {
			return "", err
		}
		if err := c.call(ctx, "PATCH", "/v1/webhooks/endpoints/"+e.ID+"/secret", nil, &e); err != nil {
			return "", err
		}
		fmt.Fprintf(out, "Webhook  %s: found, with a new secret\n", url)
		return e.Secret, nil
	}
	var e endpoint
	if err := c.call(ctx, "POST", "/v1/webhooks/endpoints", map[string]any{"url": url, "name": "Meshly", "format": "raw", "events": events, "api_version": polarVersion}, &e); err != nil {
		return "", err
	}
	fmt.Fprintf(out, "Webhook  %s: made\n", url)
	return e.Secret, nil
}

// envValue is name's value in an environment file (the last one counts).
func envValue(file, name string) string {
	v := ""
	for _, l := range strings.Split(file, "\n") {
		if x, ok := strings.CutPrefix(strings.TrimSpace(l), name+"="); ok {
			v = strings.Trim(strings.TrimSpace(x), `"'`)
		}
	}
	return v
}

// writeEnv puts set into the environment file at path, in place of earlier
// values (an empty one only takes those out), and keeps the old file beside
// it. Everything else in the file, its owner and who may read it stay.
func writeEnv(path string, old []byte, set [][2]string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	var b strings.Builder
next:
	for _, l := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
		for _, kv := range set {
			if strings.HasPrefix(strings.TrimSpace(l), kv[0]+"=") {
				continue next
			}
		}
		b.WriteString(l + "\n")
	}
	for _, kv := range set {
		if kv[1] != "" {
			b.WriteString(kv[0] + "=" + kv[1] + "\n")
		}
	}
	backup := path + ".bak-" + time.Now().UTC().Format("20060102-150405")
	for _, f := range []struct {
		name string
		data []byte
	}{{backup, old}, {path + ".new", []byte(b.String())}} {
		// Secrets: never readable by more people than the file itself, not even for a moment.
		w, err := os.OpenFile(f.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}
		_, err = w.Write(f.data)
		err = errors.Join(err, w.Chmod(st.Mode().Perm()), sameOwner(w, st), w.Sync(), w.Close())
		if err != nil {
			os.Remove(f.name)
			return "", err
		}
	}
	if err := os.Rename(path+".new", path); err != nil {
		os.Remove(path + ".new")
		return "", err
	}
	return filepath.Base(backup), nil
}

// sameOwner gives w the owner of the file st describes.
func sameOwner(w *os.File, st os.FileInfo) error {
	if o, ok := st.Sys().(*syscall.Stat_t); ok {
		return w.Chown(int(o.Uid), int(o.Gid))
	}
	return nil
}
