package config

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildTLSConfig(t *testing.T) {
	// 200 only when the client presented a certificate
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()

	// The server's self-signed pair doubles as CA and client cert
	pair := srv.TLS.Certificates[0]
	keyDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, typ string, der []byte) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	certFile := write("cert.pem", "CERTIFICATE", pair.Certificate[0])
	keyFile := write("key.pem", "PRIVATE KEY", keyDER)

	// Status code, or -1 when the TLS handshake fails
	status := func(cfg *tls.Config) int {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = cfg
		resp, err := (&http.Client{Transport: transport}).Get(srv.URL)
		if err != nil {
			return -1
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	for _, c := range []struct {
		name            string
		skip            bool
		ca, cert, key   string
		wantStatusOrErr int
	}{
		{"untrusted by default", false, "", "", "", -1},
		{"skip verify", true, "", "", "", http.StatusUnauthorized},
		{"custom CA", false, certFile, "", "", http.StatusUnauthorized},
		{"mTLS", false, certFile, certFile, keyFile, http.StatusOK},
	} {
		cfg, err := buildTLSConfig(c.skip, c.ca, c.cert, c.key)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := status(cfg); got != c.wantStatusOrErr {
			t.Errorf("%s: got %d, want %d", c.name, got, c.wantStatusOrErr)
		}
	}

	for _, bad := range [][3]string{
		{"missing.pem", "", ""}, // unreadable CA
		{keyFile, "", ""},       // CA file without certificates
		{"", certFile, ""},      // cert without key
		{"", "", keyFile},       // key without cert
	} {
		if _, err := buildTLSConfig(false, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("ca=%q cert=%q key=%q: want error", bad[0], bad[1], bad[2])
		}
	}
}
