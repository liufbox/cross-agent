package lan

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func makeNonP256Cert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P384: %v", err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "p384-test"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        leaf,
	}
}

func TestMTLSHandshakeAndPinning(t *testing.T) {
	serverID, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatalf("server identity: %v", err)
	}
	clientID, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatalf("client identity: %v", err)
	}
	otherID, err := LoadOrCreateIdentity(t.TempDir())
	if err != nil {
		t.Fatalf("other identity: %v", err)
	}

	var (
		gotPeerID   string
		gotPeerSPKI []byte
		gotOK       bool
		gotVersion  uint16
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		gotVersion = r.TLS.Version
		gotPeerID, gotPeerSPKI, gotOK = PeerMachineID(r)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.TLS = ServerTLSConfig(serverID)
	srv.StartTLS()
	defer srv.Close()

	// 1. Right pin succeeds over TLS 1.3 and server extracts exact client MachineID.
	hc := NewHTTPClient(clientID, serverID.MachineID, 3*time.Second)
	resp, err := hc.Get(srv.URL + "/ok")
	if err != nil {
		t.Fatalf("mTLS GET with right pin failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotVersion != tls.VersionTLS13 {
		t.Fatalf("TLS version = %x, want TLS 1.3 (%x)", gotVersion, tls.VersionTLS13)
	}
	if !gotOK || gotPeerID != clientID.MachineID || !bytes.Equal(gotPeerSPKI, clientID.SPKIDER) {
		t.Fatalf("PeerMachineID mismatch: ok=%v got=%q want=%q", gotOK, gotPeerID, clientID.MachineID)
	}

	// 2. Redirect is not followed.
	redirResp, err := hc.Get(srv.URL + "/redirect")
	if err != nil {
		t.Fatalf("redirect request err: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302 (not followed)", redirResp.StatusCode)
	}

	// 3. Wrong pin fails handshake.
	wrongPinClient := NewHTTPClient(clientID, otherID.MachineID, 3*time.Second)
	if resp, err := wrongPinClient.Get(srv.URL + "/ok"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected handshake failure with wrong pin")
	}

	// 4. Empty / invalid pin fails handshake.
	for _, badPin := range []string{"", "not-a-pin", serverID.MachineID[:63] + "Z"} {
		badClient := NewHTTPClient(clientID, badPin, 3*time.Second)
		if resp, err := badClient.Get(srv.URL + "/ok"); err == nil {
			_ = resp.Body.Close()
			t.Fatalf("expected handshake failure with invalid pin %q", badPin)
		}
	}

	// 5. Missing client certificate fails handshake.
	noCertClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: ClientTLSConfig(nil, serverID.MachineID),
		},
	}
	if resp, err := noCertClient.Get(srv.URL + "/ok"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected handshake failure without client certificate")
	}

	// 6. Non-P-256 client cert rejected by server.
	p384Cert := makeNonP256Cert(t)
	p384ClientID := &Identity{Cert: p384Cert}
	p384Client := NewHTTPClient(p384ClientID, serverID.MachineID, 3*time.Second)
	if resp, err := p384Client.Get(srv.URL + "/ok"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected server to reject P-384 client certificate")
	}
}
