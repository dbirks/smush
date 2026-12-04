// Command livetls runs a local dual-listener HTTPS test server for live TLS,
// SPKI pinning, and redirect verification on iOS and watchOS simulators.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Descriptor struct {
	BaseURL      string `json:"baseURL"`
	SecondaryURL string `json:"secondaryURL"`
	PortA        int    `json:"portA"`
	PortB        int    `json:"portB"`
	PinA         string `json:"pinA"`
	PinB         string `json:"pinB"`
}

type requestJournal struct {
	mu     sync.Mutex
	counts map[string]int
}

func newRequestJournal() *requestJournal {
	return &requestJournal{counts: make(map[string]int)}
}

func (j *requestJournal) record(path string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.counts[path]++
}

func (j *requestJournal) count(path string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.counts[path]
}

type serverConfig struct {
	portA   int
	portB   int
	journal *requestJournal
}

func loadCertAndPin(certPath, keyPath string) (tls.Certificate, string, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("load key pair (%s, %s): %w", certPath, keyPath, err)
	}
	if len(cert.Certificate) == 0 {
		return tls.Certificate{}, "", fmt.Errorf("no certificates in %s", certPath)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("parse leaf certificate %s: %w", certPath, err)
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	pin := "sha256:" + base64.StdEncoding.EncodeToString(sum[:])
	return cert, pin, nil
}

func newHandler(cfg serverConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path

		if path == "/journal" {
			handleJournal(w, r, cfg.journal)
			return
		}

		cfg.journal.record(path)

		switch path {
		case "/ready":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ready\n"))
			return
		case "/ping":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		case "/api/v1/info":
			writeJSON(w, http.StatusOK, map[string]any{
				"protocolVersion": 1,
				"serverId":        "smush-live-tls",
				"version":         "1.0.0",
			})
			return
		case "/redirect/same-origin":
			http.Redirect(w, r, "/ping", http.StatusFound)
			return
		case "/redirect/cross-origin-port":
			target := fmt.Sprintf("https://127.0.0.1:%d/evil/default", cfg.portB)
			http.Redirect(w, r, target, http.StatusFound)
			return
		case "/redirect/cross-origin-host":
			target := fmt.Sprintf("https://127.0.0.2:%d/evil-host/default", cfg.portA)
			http.Redirect(w, r, target, http.StatusFound)
			return
		case "/redirect/http-downgrade":
			target := fmt.Sprintf("http://127.0.0.1:%d/downgraded/default", cfg.portA)
			http.Redirect(w, r, target, http.StatusFound)
			return
		}

		if strings.HasPrefix(path, "/case/") {
			if handleCaseRedirect(w, r, cfg) {
				return
			}
		}

		if strings.HasPrefix(path, "/evil/") || strings.HasPrefix(path, "/evil-host/") || strings.HasPrefix(path, "/downgraded/") {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path})
			return
		}

		http.NotFound(w, r)
	})
}

func handleCaseRedirect(w http.ResponseWriter, r *http.Request, cfg serverConfig) bool {
	trimmed := strings.TrimPrefix(r.URL.Path, "/case/")
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	kind := parts[0]
	nonce := parts[1]
	rest := ""
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}

	switch kind {
	case "same-origin":
		target := "/ping"
		if strings.HasSuffix(rest, "/api/v1/info") {
			target = "/api/v1/info"
		}
		http.Redirect(w, r, target, http.StatusFound)
		return true
	case "cross-origin-port":
		target := fmt.Sprintf("https://127.0.0.1:%d/evil/%s", cfg.portB, nonce)
		http.Redirect(w, r, target, http.StatusFound)
		return true
	case "cross-origin-host":
		target := fmt.Sprintf("https://127.0.0.2:%d/evil-host/%s", cfg.portA, nonce)
		http.Redirect(w, r, target, http.StatusFound)
		return true
	case "http-downgrade":
		target := fmt.Sprintf("http://127.0.0.1:%d/downgraded/%s", cfg.portA, nonce)
		http.Redirect(w, r, target, http.StatusFound)
		return true
	default:
		return false
	}
}

func handleJournal(w http.ResponseWriter, r *http.Request, j *requestJournal) {
	target := r.URL.Query().Get("path")
	if target == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing path query parameter"})
		return
	}
	count := j.count(target)
	if expectRaw := r.URL.Query().Get("expect"); expectRaw != "" {
		want, err := strconv.Atoi(expectRaw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid expect query parameter"})
			return
		}
		if count != want {
			writeJSON(w, http.StatusConflict, map[string]any{
				"path":     target,
				"count":    count,
				"expected": want,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":  target,
		"count": count,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeDescriptorAtomic(path string, desc Descriptor) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(desc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func startListeners(
	listenA, listenB string,
	certA, certB tls.Certificate,
	pinA, pinB string,
) (Descriptor, *http.Server, *http.Server, net.Listener, net.Listener, error) {
	lnA, err := net.Listen("tcp4", listenA)
	if err != nil {
		return Descriptor{}, nil, nil, nil, nil, fmt.Errorf("listen A (%s): %w", listenA, err)
	}
	lnB, err := net.Listen("tcp4", listenB)
	if err != nil {
		_ = lnA.Close()
		return Descriptor{}, nil, nil, nil, nil, fmt.Errorf("listen B (%s): %w", listenB, err)
	}

	portA := lnA.Addr().(*net.TCPAddr).Port
	portB := lnB.Addr().(*net.TCPAddr).Port

	handler := newHandler(serverConfig{
		portA:   portA,
		portB:   portB,
		journal: newRequestJournal(),
	})

	srvA := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certA},
		},
	}
	srvB := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certB},
		},
	}

	desc := Descriptor{
		BaseURL:      fmt.Sprintf("https://127.0.0.1:%d", portA),
		SecondaryURL: fmt.Sprintf("https://127.0.0.1:%d", portB),
		PortA:        portA,
		PortB:        portB,
		PinA:         pinA,
		PinB:         pinB,
	}
	return desc, srvA, srvB, tls.NewListener(lnA, srvA.TLSConfig), tls.NewListener(lnB, srvB.TLSConfig), nil
}

func main() {
	certAPath := flag.String("cert-a", "", "path to PEM certificate for listener A")
	keyAPath := flag.String("key-a", "", "path to PEM private key for listener A")
	certBPath := flag.String("cert-b", "", "path to PEM certificate for listener B")
	keyBPath := flag.String("key-b", "", "path to PEM private key for listener B")
	listenA := flag.String("listen-a", "127.0.0.1:0", "listen address for listener A")
	listenB := flag.String("listen-b", "127.0.0.1:0", "listen address for listener B")
	descriptorPath := flag.String("descriptor", "", "optional path to write JSON descriptor")
	flag.Parse()

	if *certAPath == "" || *keyAPath == "" || *certBPath == "" || *keyBPath == "" {
		log.Fatal("-cert-a, -key-a, -cert-b, and -key-b are required")
	}

	certA, pinA, err := loadCertAndPin(*certAPath, *keyAPath)
	if err != nil {
		log.Fatal(err)
	}
	certB, pinB, err := loadCertAndPin(*certBPath, *keyBPath)
	if err != nil {
		log.Fatal(err)
	}

	desc, srvA, srvB, tlsLnA, tlsLnB, err := startListeners(*listenA, *listenB, certA, certB, pinA, pinB)
	if err != nil {
		log.Fatal(err)
	}

	errCh := make(chan error, 2)
	go func() {
		if err := srvA.Serve(tlsLnA); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("server A: %w", err)
		}
	}()
	go func() {
		if err := srvB.Serve(tlsLnB); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("server B: %w", err)
		}
	}()

	if *descriptorPath != "" {
		if err := writeDescriptorAtomic(*descriptorPath, desc); err != nil {
			log.Fatalf("write descriptor: %v", err)
		}
	}

	log.Printf("livetls listening: base=%s secondary=%s", desc.BaseURL, desc.SecondaryURL)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		log.Fatal(err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srvA.Shutdown(shutdownCtx)
	_ = srvB.Shutdown(shutdownCtx)
}
