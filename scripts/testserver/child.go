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
	"strconv"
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

// parentPIDFromEnv reads the supervisor PID the supervisor passes at child launch
// (SMUSH_TESTSERVER_PARENT_PID, RR18-001). 0 means unknown (manual -child runs) and
// disables the parent watcher.
func parentPIDFromEnv() int {
	pid, _ := strconv.Atoi(os.Getenv("SMUSH_TESTSERVER_PARENT_PID"))
	return pid
}

// runChild is the -child mode (and the child-entry test under `go test`). It blocks until
// the supervisor sends SIGTERM, then drains, closes the API (DB + lock) and exits.
func runChild(home, readyFile, certFile, keyFile string) {
	log.SetPrefix("testserver-child: ")
	// RR18-001: establish the supervisor relationship BEFORE any other startup work
	// (warm-up, DB open, listener bind). The supervisor passes its own PID; if it is
	// already gone the child has been reparented (launchd/1 on macOS) and would serve
	// indefinitely against the replacement parent, so it exits now. While running, the
	// watcher polls os.Getppid() and exits when the supervisor dies. On Linux the
	// supervisor additionally sets Pdeathsig=SIGKILL (child_linux.go).
	parentPID := parentPIDFromEnv()
	if parentPID > 0 && os.Getppid() != parentPID {
		log.Fatalf("testserver-child: supervisor %d already gone (ppid %d); exiting", parentPID, os.Getppid())
	}
	parentGone := make(chan struct{})
	if parentPID > 0 {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for range ticker.C {
				if os.Getppid() != parentPID {
					log.Printf("testserver-child: supervisor %d gone (ppid %d); exiting", parentPID, os.Getppid())
					close(parentGone)
					return
				}
			}
		}()
	}
	// A fresh process pays the one-off wasm engine compile here, at startup, not inside
	// a client request's deadline (see warm.go) — which is why the ready file is written
	// only after the warm-up succeeds.
	//
	// SMUSH_TESTSERVER_CHILD_WARM_DELAY is a test hook (set by
	// TestSignalDuringStartupKillsChildAndRemovesDir) that blocks warm-up so a startup
	// signal is guaranteed to land before the child is ready (RR18-001).
	if d := os.Getenv("SMUSH_TESTSERVER_CHILD_WARM_DELAY"); d != "" {
		dur, err := time.ParseDuration(d)
		if err != nil {
			log.Fatalf("testserver-child: bad SMUSH_TESTSERVER_CHILD_WARM_DELAY %q: %v", d, err)
		}
		log.Printf("testserver-child: delaying warm-up by %s (test hook)", dur)
		select {
		case <-time.After(dur):
		case <-parentGone:
			return
		}
	}
	// Warm-up can run for a while; if the supervisor dies meanwhile the watcher fires
	// and the child exits instead of finishing startup and serving (RR18-001).
	warmDone := make(chan error, 1)
	go func() { warmDone <- warmBackendLogged("child startup") }()
	select {
	case err := <-warmDone:
		if err != nil {
			log.Fatal(err)
		}
	case <-parentGone:
		return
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
	srv, err := api.New(context.Background(), api.Options{Paths: paths, Server: config.DefaultServer(),
		// The native CI suites enroll many devices from one loopback IP; the default
		// per-IP limit of 5 fires 429 QUOTA mid-run (Apple run 47349702482).
		PairingPerIPLimit: 1000})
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
	// death; RR17-001, RR18-001 — the parent watcher from startup is still running).
	// On Linux the supervisor additionally sets Pdeathsig=SIGKILL on this process
	// (child_linux.go).
	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()
	select {
	case <-ctx.Done():
	case <-parentGone:
	}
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
