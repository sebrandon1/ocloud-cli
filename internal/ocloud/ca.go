package ocloud

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// FetchedCA is the certificate chain a server presents.
type FetchedCA struct {
	// PEM is the chain, for --ca-file.
	PEM []byte
	// Fingerprints are the SHA-256 fingerprints, to check out of band.
	Fingerprints []string
}

// FetchCA collects the certificate chain an API server presents. The chain
// is only collected, never trusted: the fingerprints are printed so the user
// can compare them with the cluster's own value before using the file.
func FetchCA(ctx context.Context, address, serverName string) (*FetchedCA, error) {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{
			// Collection only; nothing is authenticated with this handshake.
			InsecureSkipVerify: true,
			ServerName:         serverName,
			MinVersion:         tls.VersionTLS12,
		},
	}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", address, err)
	}
	defer func() { _ = conn.Close() }()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return nil, errors.New("not a TLS connection")
	}
	peers := tc.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return nil, fmt.Errorf("%s sent no certificate", address)
	}
	out := &FetchedCA{}
	for _, cert := range peers {
		out.PEM = append(out.PEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})...)
		sum := sha256.Sum256(cert.Raw)
		out.Fingerprints = append(out.Fingerprints, "SHA256:"+fingerprint(sum))
	}
	return out, nil
}

// fingerprint formats a SHA-256 digest as colon-separated hex bytes.
func fingerprint(sum [32]byte) string {
	h := hex.EncodeToString(sum[:])
	parts := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}
