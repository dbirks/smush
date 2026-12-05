package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startStallServers starts a livetls pair with explicit deadlines.
func startStallServers(t *testing.T, to timeouts) (Descriptor, string) {
	t.Helper()
	dir := t.TempDir()
	certAPath, keyAPath, pinA := generateTestCert(t, dir, "a")
	certBPath, keyBPath, pinB := generateTestCert(t, dir, "b")
	certA, err := tls.LoadX509KeyPair(certAPath, keyAPath)
	if err != nil {
		t.Fatalf("load A: %v", err)
	}
	certB, err := tls.LoadX509KeyPair(certBPath, keyBPath)
	if err != nil {
		t.Fatalf("load B: %v", err)
	}
	desc, srvA, srvB, lnA, lnB, err := startListeners("127.0.0.1:0", "127.0.0.1:0", certA, certB, pinA, pinB, to)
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
	return desc, pinA
}

func spkiPinOf(leaf *x509.Certificate) string {
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return "sha256:" + base64.StdEncoding.EncodeToString(sum[:])
}

func pinnedClientConfig(pin string) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // test peer; SPKI pin verified below.
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("no peer certificates")
			}
			leaf, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			if got := spkiPinOf(leaf); got != pin {
				return errors.New("pin mismatch: " + got)
			}
			return nil
		},
	}
}

// dialStalled connects to listener A and stalls before starting the TLS
// handshake, mirroring the cold-watchOS-simulator ClientHello stall of
// docs/research/watchos-livetls-flake.md §3.
func dialStalled(t *testing.T, addr string, stall time.Duration) net.Conn {
	t.Helper()
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	time.Sleep(stall)
	return raw
}

func handshakePinned(t *testing.T, raw net.Conn, pin string) *tls.Conn {
	t.Helper()
	conn := tls.Client(raw, pinnedClientConfig(pin))
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	return conn
}

// getPinned sends one GET over an established pinned connection and returns
// the response status.
func getPinned(t *testing.T, conn *tls.Conn, url string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func isConnSevered(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var oe *net.OpError
	return errors.As(err, &oe) && errors.Is(oe.Err, syscall.ECONNRESET)
}

// A first handshake that stalls longer than the old 5 s ReadHeaderTimeout
// derived budget but stays inside the explicit handshake budget must succeed
// (docs/research/watchos-livetls-flake.md §5.1).
func TestHandshakeStallWithinBudgetSucceeds(t *testing.T) {
	const budget = 1200 * time.Millisecond
	desc, pin := startStallServers(t, timeouts{handshakeTimeout: budget, readHeaderTimeout: readHeaderTimeout})
	raw := dialStalled(t, strings.TrimPrefix(desc.BaseURL, "https://"), budget/2) // stall 600 ms
	conn := handshakePinned(t, raw, pin)
	defer func() { _ = conn.Close() }()
	if code := getPinned(t, conn, desc.BaseURL+"/ping"); code != http.StatusOK {
		t.Fatalf("GET /ping status = %d, want 200", code)
	}
}

// A connection that stalls beyond the handshake budget must be severed by the
// server before the client ever sends a ClientHello.
func TestHandshakeStallBeyondBudgetSevered(t *testing.T) {
	const budget = 300 * time.Millisecond
	desc, _ := startStallServers(t, timeouts{handshakeTimeout: budget, readHeaderTimeout: readHeaderTimeout})
	raw := dialStalled(t, strings.TrimPrefix(desc.BaseURL, "https://"), budget+500*time.Millisecond)
	if err := raw.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	n, err := raw.Read(make([]byte, 1))
	if n != 0 || err == nil {
		t.Fatalf("expected server-severed connection, read n=%d err=%v", n, err)
	}
	if !isConnSevered(err) {
		t.Fatalf("expected EOF or connection reset after sever, got %v", err)
	}
}

// The handshake fix must not loosen the plaintext HTTP bounds: a stalled
// header read after a completed handshake still gets severed by
// ReadHeaderTimeout.
func TestReadHeaderTimeoutStillSeversStalledRequest(t *testing.T) {
	const headerBudget = 400 * time.Millisecond
	desc, pin := startStallServers(t, timeouts{handshakeTimeout: 2 * time.Second, readHeaderTimeout: headerBudget})
	raw := dialStalled(t, strings.TrimPrefix(desc.BaseURL, "https://"), 0)
	conn := handshakePinned(t, raw, pin)
	defer func() { _ = conn.Close() }()

	time.Sleep(headerBudget + 600*time.Millisecond)
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	n, err := conn.Read(make([]byte, 1))
	if n != 0 || err == nil {
		t.Fatalf("expected server-severed connection after stalled headers, read n=%d err=%v", n, err)
	}
	if !isConnSevered(err) {
		t.Fatalf("expected EOF or connection reset after header timeout, got %v", err)
	}
}

// The -tls-handshake-timeout flag is wired through end to end: a process
// started with a 1 s budget severs a silent connection within ~2.5 s and the
// server log names the budget.
func TestFlagSeversStalledHandshake(t *testing.T) {
	bin, dir := buildServerBinary(t)
	descPath := dir + "/descriptor.json"
	logPath := dir + "/server.log"
	cmd := exec.Command(bin,
		"-cert-a", dir+"/a.crt", "-key-a", dir+"/a.key",
		"-cert-b", dir+"/b.crt", "-key-b", dir+"/b.key",
		"-descriptor", descPath,
		"-tls-handshake-timeout", "1s",
	)
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("open server log: %v", err)
	}
	defer func() { _ = logFile.Close() }()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	waitDescriptor(t, descPath, 15*time.Second)

	addr := descriptorAddrA(t, descPath)
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = raw.Close() }()
	time.Sleep(2500 * time.Millisecond) // budget 1 s + grace
	if err := raw.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	n, err := raw.Read(make([]byte, 1))
	if n != 0 || err == nil {
		t.Fatalf("expected server-severed connection, read n=%d err=%v", n, err)
	}
	if !isConnSevered(err) {
		t.Fatalf("expected EOF or connection reset after sever, got %v", err)
	}
	_ = logFile.Sync()
	logBytes := mustRead(t, logPath)
	if !strings.Contains(logBytes, "http: TLS handshake error from") || !strings.Contains(logBytes, "handshake budget 1s") {
		t.Fatalf("server log missing handshake-budget sever evidence:\n%s", logBytes)
	}
}

// An out-of-range -tls-handshake-timeout must be refused rather than silently
// disabling (or unbounding) the handshake deadline.
func TestFlagRejectsOutOfRangeHandshakeTimeout(t *testing.T) {
	bin, dir := buildServerBinary(t)
	for _, bad := range []string{"0s", "-1s", "6m"} {
		cmd := exec.Command(bin,
			"-cert-a", dir+"/a.crt", "-key-a", dir+"/a.key",
			"-cert-b", dir+"/b.crt", "-key-b", dir+"/b.key",
			"-tls-handshake-timeout", bad,
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("-tls-handshake-timeout %s accepted, want refusal (output: %s)", bad, out)
		}
		if !strings.Contains(string(out), "out of range") {
			t.Fatalf("-tls-handshake-timeout %s refused for the wrong reason: %s", bad, out)
		}
	}
}

// buildServerBinary compiles this package's command and generates throwaway
// listener certificates in the returned scratch dir.
func buildServerBinary(t *testing.T) (bin, dir string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go toolchain not on PATH: %v", err)
	}
	dir = t.TempDir()
	bin = dir + "/livetls-test-server"
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = pkgDir(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for _, name := range []string{"a", "b"} {
		certPath, keyPath, _ := generateTestCert(t, dir, name)
		if err := os.Rename(certPath, dir+"/"+name+".crt"); err != nil {
			t.Fatalf("rename cert: %v", err)
		}
		if err := os.Rename(keyPath, dir+"/"+name+".key"); err != nil {
			t.Fatalf("rename key: %v", err)
		}
	}
	return bin, dir
}

func pkgDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return wd
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func waitDescriptor(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("descriptor %s not written within %v", path, timeout)
}

func descriptorAddrA(t *testing.T, path string) string {
	t.Helper()
	var d Descriptor
	if err := json.Unmarshal([]byte(mustRead(t, path)), &d); err != nil {
		t.Fatalf("parse descriptor: %v", err)
	}
	port, err := json.Marshal(d.PortA)
	if err != nil {
		t.Fatalf("marshal port: %v", err)
	}
	return net.JoinHostPort("127.0.0.1", string(port))
}
