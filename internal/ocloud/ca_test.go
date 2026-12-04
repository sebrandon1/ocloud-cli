package ocloud

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	fetched, err := FetchCA(context.Background(), srv.Listener.Addr().String(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode(fetched.PEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("PEM = %q", fetched.PEM)
	}
	if len(fetched.Fingerprints) != 1 || !strings.HasPrefix(fetched.Fingerprints[0], "SHA256:") ||
		len(strings.Split(strings.TrimPrefix(fetched.Fingerprints[0], "SHA256:"), ":")) != 32 {
		t.Errorf("fingerprints = %v", fetched.Fingerprints)
	}
	if _, err := FetchCA(context.Background(), "127.0.0.1:1", "x"); err == nil {
		t.Error("closed port: expected an error")
	}
}
