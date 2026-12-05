package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func generateTestCert(t *testing.T, dir, prefix string) (certPath, keyPath, pin string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "smush-test-" + prefix},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	pin = "sha256:" + base64.StdEncoding.EncodeToString(sum[:])

	certPath = filepath.Join(dir, prefix+".crt")
	keyPath = filepath.Join(dir, prefix+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath, pin
}

func pinnedHTTPClient(t *testing.T, expectedPin string) *http.Client {
	t.Helper()
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // Verified via VerifyPeerCertificate SPKI pin below.
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					leaf, err := x509.ParseCertificate(rawCerts[0])
					if err != nil {
						return err
					}
					sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
					got := "sha256:" + base64.StdEncoding.EncodeToString(sum[:])
					if got != expectedPin {
						return http.ErrNotSupported
					}
					return nil
				},
			},
		},
	}
}

func TestLiveTLSServerListenersRedirectsAndJournal(t *testing.T) {
	dir := t.TempDir()
	certAPath, keyAPath, wantPinA := generateTestCert(t, dir, "a")
	certBPath, keyBPath, wantPinB := generateTestCert(t, dir, "b")
	if wantPinA == wantPinB {
		t.Fatal("expected distinct SPKI pins")
	}

	certA, pinA, err := loadCertAndPin(certAPath, keyAPath)
	if err != nil {
		t.Fatalf("loadCertAndPin A: %v", err)
	}
	certB, pinB, err := loadCertAndPin(certBPath, keyBPath)
	if err != nil {
		t.Fatalf("loadCertAndPin B: %v", err)
	}
	if pinA != wantPinA || pinB != wantPinB {
		t.Fatalf("pin mismatch: got (%s, %s), want (%s, %s)", pinA, pinB, wantPinA, wantPinB)
	}

	desc, srvA, srvB, lnA, lnB, err := startListeners("127.0.0.1:0", "127.0.0.1:0", certA, certB, pinA, pinB, timeoutsFor(defaultHandshakeTimeout))
	if err != nil {
		t.Fatalf("startListeners: %v", err)
	}
	go func() { _ = srvA.Serve(lnA) }()
	go func() { _ = srvB.Serve(lnB) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srvA.Shutdown(ctx)
		_ = srvB.Shutdown(ctx)
	})

	clientA := pinnedHTTPClient(t, pinA)
	clientB := pinnedHTTPClient(t, pinB)

	resp, err := clientA.Get(desc.BaseURL + "/ping")
	if err != nil {
		t.Fatalf("GET /ping on A: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /ping status = %d, want 200", resp.StatusCode)
	}

	respInfo, err := clientA.Get(desc.BaseURL + "/api/v1/info")
	if err != nil {
		t.Fatalf("GET /api/v1/info on A: %v", err)
	}
	var info struct {
		ProtocolVersion int    `json:"protocolVersion"`
		ServerID        string `json:"serverId"`
		Version         string `json:"version"`
	}
	if err := json.NewDecoder(respInfo.Body).Decode(&info); err != nil {
		_ = respInfo.Body.Close()
		t.Fatalf("decode /api/v1/info: %v", err)
	}
	_ = respInfo.Body.Close()
	if info.ServerID != "smush-live-tls" || info.ProtocolVersion != 1 {
		t.Fatalf("unexpected info payload: %+v", info)
	}

	// Mismatched pin against listener B fails TLS verification.
	if r, err := clientA.Get(desc.SecondaryURL + "/ping"); err == nil {
		_ = r.Body.Close()
		t.Fatal("expected listener B to fail with pin A")
	}
	if r, err := clientB.Get(desc.SecondaryURL + "/ping"); err != nil {
		t.Fatalf("GET /ping on B with pin B: %v", err)
	} else {
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET /ping on B status = %d, want 200", r.StatusCode)
		}
	}

	// Cross-origin redirect returns 302 pointing to listener B and leaves /evil/n1 unrequested.
	redirResp, err := clientA.Get(desc.BaseURL + "/case/cross-origin-port/n1/api/v1/info")
	if err != nil {
		t.Fatalf("GET cross-origin-port: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", redirResp.StatusCode)
	}
	if got, want := redirResp.Header.Get("Location"), desc.SecondaryURL+"/evil/n1"; got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}

	jResp, err := clientA.Get(desc.BaseURL + "/journal?path=/evil/n1&expect=0")
	if err != nil {
		t.Fatalf("GET /journal: %v", err)
	}
	_ = jResp.Body.Close()
	if jResp.StatusCode != http.StatusOK {
		t.Fatalf("journal status = %d, want 200", jResp.StatusCode)
	}
}
