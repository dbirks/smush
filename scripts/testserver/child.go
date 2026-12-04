// The API child process: the real smush API as a supervised OS process (RR16-001).
//
// The supervisor owns the fixture dir, the external TLS listener and the test hooks; the
// child opens the same data dir (holding the single-writer instance lock), listens on a
// private loopback port, and is reached only through the supervisor's reverse proxy.
// Restarting means killing this process and starting a new one: process-global state
// (caches, in-memory locks, driver instances) is genuinely gone, and durability comes from
// the on-disk database.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/config"
)

// The child serves TLS with the SAME certificate the supervisor publishes in the
// descriptor. This is not cosmetic: the API reconstructs the DPoP htu claim from the
// observed scheme (r.TLS) and Host (internal/api), and the native clients sign
// https://<supervisor-host>/... into every proof, so a plain-HTTP child would reject
// every proof as a host/scheme mismatch.

// childReady is what a child writes to the ready file (atomic rename) once it is fully
// ready: wasm engine warmed, API server constructed, listener bound. The supervisor only
// routes client traffic after this file appears, so no client request can pay for the
// one-off engine compile of a fresh process.
type childReady struct {
	PID  int              `json:"pid"`
	Addr string           `json:"addr"`
	Warm *wasm.CacheStats `json:"warm,omitempty"`
	// BootstrapToken is the one-time bootstrap token, present only when this child
	// created a fresh database; the supervisor redeems it through the API.
	BootstrapToken string `json:"bootstrapToken,omitempty"`
}

func writeChildReady(path string, r childReady) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readChildReady(path string) (childReady, error) {
	var r childReady
	data, err := os.ReadFile(path)
	if err != nil {
		return childReady{}, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return childReady{}, err
	}
	return r, nil
}

// runChild is the -child mode (and the child-entry test under `go test`). It blocks until
// the supervisor sends SIGTERM, then drains, closes the API (DB + lock) and exits.
func runChild(home, readyFile, certFile, keyFile string) {
	log.SetPrefix("testserver-child: ")
	// A fresh process pays the one-off wasm engine compile here, at startup, not inside
	// a client request's deadline (see warm.go) — which is why the ready file is written
	// only after the warm-up succeeds.
	if err := warmBackendLogged("child startup"); err != nil {
		log.Fatal(err)
	}
	warm := wasm.CompileCacheStats()
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		log.Fatal(err)
	}
	paths, err := config.ResolvePaths(home)
	if err != nil {
		log.Fatal(err)
	}
	srv, err := api.New(context.Background(), api.Options{Paths: paths, Server: config.DefaultServer()})
	if err != nil {
		log.Fatal(err)
	}
	bootstrap, created, err := srv.Bootstrap(context.Background())
	if err != nil {
		_ = srv.Close()
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = srv.Close()
		log.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go func() { _ = hs.Serve(tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})) }()
	ready := childReady{PID: os.Getpid(), Addr: ln.Addr().String(), Warm: &warm}
	if created {
		ready.BootstrapToken = bootstrap
	}
	if err := writeChildReady(readyFile, ready); err != nil {
		_ = hs.Close()
		_ = srv.Close()
		log.Fatal(err)
	}
	// Wait for SIGTERM (normal stop/restart) or parent death (abrupt supervisor
	// death; RR17-001). On Linux the supervisor sets Pdeathsig=SIGKILL on this
	// process (child_linux.go); on macOS there is no such kernel mechanism, so the
	// child watches its parent itself: if the supervisor dies, the child is
	// reparented (launchd, PID 1) and we notice the ppid change within ~1s.
	originalPPID := os.Getppid()
	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()
	if runtime.GOOS == "darwin" {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for range ticker.C {
				if os.Getppid() != originalPPID {
					log.Printf("testserver-child: parent %d gone; exiting", originalPPID)
					cancel()
					return
				}
			}
		}()
	}
	<-ctx.Done()
	cancel()
	// Graceful stop inside the supervisor's grace period: stop accepting, drain
	// in-flight requests, close the database and release the single-writer lock.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), childStopGrace-time.Second)
	_ = hs.Shutdown(shutdownCtx)
	cancel()
	if err := srv.Close(); err != nil {
		log.Printf("testserver-child: close: %v", err)
	}
	_ = os.Remove(readyFile)
}
