// Package objstore keeps immutable objects (VPS copies' packs) in a folder
// or an S3-compatible bucket: Amazon S3, Cloudflare R2, Backblaze B2, or a
// local S3 server for tests. S3 requests are signed with AWS Signature V4,
// by hand: it is a few dozen lines, against a large SDK.
package objstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Store keeps objects by key. Keys are like vps/v-1/3/12-0.pack.
type Store interface {
	Put(ctx context.Context, key string, data []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error // deleting what isn't there is no error
	String() string                               // where it keeps them, for logs (no secrets)
}

// ErrNotFound: no object has that key.
var ErrNotFound = errors.New("no such object")

// Config is where objects go.
type Config struct {
	URL       string // a folder (/var/lib/meshly/copies or file:///…), or s3://bucket/prefix
	Endpoint  string // S3 only: e.g. https://s3.ap-southeast-2.amazonaws.com, or R2's, B2's; empty = AWS's for Region
	Region    string // S3 only; R2 takes "auto"
	AccessKey string
	SecretKey string
	PathStyle bool // S3 only: https://endpoint/bucket/key instead of https://bucket.endpoint/key
}

// Open returns the store Config names; nil (and no error) when URL is empty.
func Open(c Config) (Store, error) {
	switch {
	case c.URL == "":
		return nil, nil
	case strings.HasPrefix(c.URL, "s3://"):
		u, err := url.Parse(c.URL)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("%q: want s3://bucket/prefix", c.URL)
		}
		if c.AccessKey == "" || c.SecretKey == "" {
			return nil, errors.New("S3 needs an access key and a secret key")
		}
		if c.Region == "" {
			c.Region = "us-east-1"
		}
		ep := c.Endpoint
		if ep == "" {
			ep = "https://s3." + c.Region + ".amazonaws.com"
		}
		e, err := url.Parse(ep)
		if err != nil || e.Host == "" || (e.Scheme != "https" && e.Scheme != "http") {
			return nil, fmt.Errorf("S3 endpoint %q: want https://host", ep)
		}
		prefix := strings.Trim(u.Path, "/")
		if prefix != "" {
			prefix += "/"
		}
		return &S3{Endpoint: e, Region: c.Region, Bucket: u.Host, Prefix: prefix, AccessKey: c.AccessKey, SecretKey: c.SecretKey,
			PathStyle: c.PathStyle, Client: &http.Client{Timeout: 5 * time.Minute}}, nil
	default:
		dir := strings.TrimPrefix(c.URL, "file://")
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("%q: a folder must be an absolute path", c.URL)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		return Dir(dir), nil
	}
}

// --- a folder

// Dir keeps objects as files under a folder.
type Dir string

func (d Dir) path(key string) (string, error) {
	clean := filepath.Clean("/" + key)
	if clean == "/" || strings.Contains(key, "..") {
		return "", fmt.Errorf("bad key %q", key)
	}
	return filepath.Join(string(d), clean), nil
}

func (d Dir) Put(ctx context.Context, key string, data []byte) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p) // all or nothing
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

func (d Dir) Get(ctx context.Context, key string) ([]byte, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

func (d Dir) Delete(ctx context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d Dir) String() string { return "folder " + string(d) }

// --- S3

// S3 keeps objects in a bucket of an S3-compatible service.
type S3 struct {
	Endpoint             *url.URL
	Region, Bucket       string
	Prefix               string // ends in / unless empty
	AccessKey, SecretKey string
	PathStyle            bool
	Client               *http.Client
	Now                  func() time.Time // tests set it
}

func (s *S3) String() string {
	return fmt.Sprintf("s3://%s/%s at %s", s.Bucket, s.Prefix, s.Endpoint.Host)
}

// target is the URL of key, and the path that is signed.
func (s *S3) target(key string) (*url.URL, string) {
	u := *s.Endpoint
	p := "/" + escapePath(s.Prefix+key)
	if s.PathStyle {
		p = "/" + escapePath(s.Bucket) + p
	} else {
		u.Host = s.Bucket + "." + u.Host
	}
	u.Path, u.RawPath = "", ""
	u.Opaque = "//" + u.Host + p // send the path exactly as signed
	return &u, p
}

func (s *S3) do(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	u, canonicalPath := s.target(key)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.URL.Opaque = u.Opaque
	sum := sha256.Sum256(body)
	payload := hex.EncodeToString(sum[:])
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	t := now().UTC()
	h := map[string]string{"host": req.URL.Host, "x-amz-content-sha256": payload, "x-amz-date": t.Format("20060102T150405Z")}
	auth := Sign(method, canonicalPath, "", h, payload, t, s.AccessKey, s.SecretKey, s.Region)
	req.Header.Set("x-amz-content-sha256", payload)
	req.Header.Set("x-amz-date", h["x-amz-date"])
	req.Header.Set("Authorization", auth)
	if method == http.MethodPut {
		req.ContentLength = int64(len(body))
	}
	return s.Client.Do(req)
}

func (s *S3) Put(ctx context.Context, key string, data []byte) error {
	resp, err := s.do(ctx, http.MethodPut, key, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return s3Error(resp, "put "+key)
}

func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := s.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if err := s3Error(resp, "get "+key); err != nil {
		return nil, err
	}
	return io.ReadAll(resp.Body)
}

func (s *S3) Delete(ctx context.Context, key string) error {
	resp, err := s.do(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return s3Error(resp, "delete "+key)
}

// s3Error turns a failed answer into an error carrying S3's own code.
func s3Error(resp *http.Response, what string) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	code := between(string(b), "<Code>", "</Code>")
	msg := between(string(b), "<Message>", "</Message>")
	return fmt.Errorf("S3 %s: %s %s %s", what, resp.Status, code, msg)
}

func between(s, a, b string) string {
	_, rest, ok := strings.Cut(s, a)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, b)
	return v
}

// escapePath escapes a key's path as Signature V4 wants: every byte but
// letters, digits, - . _ ~ and /, as %XX in upper case.
func escapePath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Sign returns the Authorization header of an AWS Signature V4 request to S3.
// headers are the signed ones, by lowercase name (host, x-amz-date,
// x-amz-content-sha256 at least); path is already escaped; query is the
// canonical query string ("" for none).
func Sign(method, path, query string, headers map[string]string, payloadHash string, t time.Time, accessKey, secretKey, region string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + strings.Join(strings.Fields(headers[k]), " ") + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{method, path, query, canonHeaders.String(), signed, payloadHash}, "\n")
	day := t.UTC().Format("20060102")
	scope := day + "/" + region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + t.UTC().Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	key := mac([]byte("AWS4"+secretKey), day)
	key = mac(key, region)
	key = mac(key, "s3")
	key = mac(key, "aws4_request")
	sig := hex.EncodeToString(mac(key, toSign))
	return "AWS4-HMAC-SHA256 Credential=" + accessKey + "/" + scope + ", SignedHeaders=" + signed + ", Signature=" + sig
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}
