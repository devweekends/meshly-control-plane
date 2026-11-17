package objstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// AWS's own worked example of a signed S3 request ("GET Object", Signature
// Version 4 examples in the S3 API reference): the same inputs must give the
// signature AWS printed.
func TestSignMatchesAWSExample(t *testing.T) {
	ts := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	empty := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	h := map[string]string{"host": "examplebucket.s3.amazonaws.com", "range": "bytes=0-9",
		"x-amz-content-sha256": empty, "x-amz-date": "20130524T000000Z"}
	got := Sign("GET", "/test.txt", "", h, empty, ts, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1")
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func roundTrip(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	data := bytes.Repeat([]byte("pack "), 1000)
	if err := s.Put(ctx, "vps/v-1/1/1-0.pack", data); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "vps/v-1/1/1-0.pack")
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("get: %v (%d bytes)", err, len(got))
	}
	if err := s.Delete(ctx, "vps/v-1/1/1-0.pack"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "vps/v-1/1/1-0.pack"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.Delete(ctx, "vps/v-1/1/1-0.pack"); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}
}

func TestDir(t *testing.T) {
	s, err := Open(Config{URL: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s)
	if err := s.Put(context.Background(), "../escape", nil); err == nil {
		t.Fatal("a key climbed out of the folder")
	}
	if s, err := Open(Config{}); s != nil || err != nil {
		t.Fatal("no URL is no store")
	}
	if _, err := Open(Config{URL: "relative/dir"}); err == nil {
		t.Fatal("a relative folder was taken")
	}
}

// With OBJSTORE_TEST_S3=http://127.0.0.1:PORT and OBJSTORE_TEST_KEY /
// OBJSTORE_TEST_SECRET / OBJSTORE_TEST_BUCKET, the S3 client runs against a
// real S3 server (a local one in WSL, see docs/operations.md).
func TestS3(t *testing.T) {
	ep := os.Getenv("OBJSTORE_TEST_S3")
	if ep == "" {
		t.Skip("set OBJSTORE_TEST_S3 to try a real S3 server")
	}
	s, err := Open(Config{URL: "s3://" + os.Getenv("OBJSTORE_TEST_BUCKET") + "/test", Endpoint: ep, Region: "us-east-1",
		AccessKey: os.Getenv("OBJSTORE_TEST_KEY"), SecretKey: os.Getenv("OBJSTORE_TEST_SECRET"), PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s)
	bad := *s.(*S3)
	bad.SecretKey = "wrong"
	if err := bad.Put(context.Background(), "x", []byte("x")); err == nil {
		t.Fatal("a wrong secret was accepted: the server isn't checking signatures")
	}
}
