// Package api assembles the Smush HTTP servers (admin origin and isolated preview origin),
// applies the security/auth middleware chain, wires domain package routes, and runs background workers.
package api

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dbirks/smush/internal/appconfig"
	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/idempotency"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/pairing"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/snapshots"
	"github.com/dbirks/smush/internal/store"
	"github.com/dbirks/smush/internal/vault"
	"github.com/dbirks/smush/internal/version"
)

const (
	shutdownTimeout = 30 * time.Second
	jtiPurgePeriod  = 5 * time.Minute
)

// Options configures a Server instance.
type Options struct {
	Paths   config.Paths
	Server  config.Server
	Log     *slog.Logger
	Now     func() time.Time
	Version map[string]any
	// PairingPerIPLimit overrides the per-client-IP enrollment attempt limit
	// (A-02; 0 keeps the default pairing.MaxEnrollmentsPerIP). It is for
	// embedders and tests — e.g. the testserver, whose native suites enroll many
	// devices from one loopback IP — and is not exposed in server config.
	PairingPerIPLimit int
}

// DeviceAuthenticator authenticates device requests (DPoP); wired once internal/devices is available.
type DeviceAuthenticator func(r *http.Request) (*httpx.Actor, error)

// Server hosts the control plane HTTP API, embedded admin console, isolated preview origin,
// and background workers.
type Server struct {
	paths    config.Paths
	cfg      config.Server
	log      *slog.Logger
	now      func() time.Time
	ver      map[string]any
	serverID string

	db      *sql.DB
	release func() error

	auth              *auth.Service
	audit             *audit.Log
	objects           *objects.Store
	vault             *vault.Vault
	connectionsReg    *connections.Registry
	connectionsBroker *connections.Broker
	jobsQueue         *jobs.Queue
	jobRunner         *jobs.Runner
	permissions       *permissions.Service
	snapshots         *snapshots.Service
	appData           *appdata.Manager
	generations       *releases.Store
	providersReg      *providers.Registry
	providers         *providers.Service
	appConfig         *appconfig.Service
	pairingPerIPLimit int

	deviceAuth DeviceAuthenticator

	adminHandler  http.Handler
	previewOrigin atomic.Value // string
	listenAddr    atomic.Value // string
	previewAddr   atomic.Value // string

	closeOnce sync.Once
	closeErr  error
}

// New opens the database, acquires the single-writer instance lock, ensures the servers row,
// constructs all wired domain services, and builds the HTTP handlers.
func New(ctx context.Context, o Options) (*Server, error) {
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Version == nil {
		o.Version = version.Info()
	}

	cfg := normalizeServerConfig(o.Server)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	// ADR-0024: the config-restore age guard is a server setting, not a compile-time constant, so
	// operators can tighten it; Validate has already rejected anything unparseable or out of range.
	maxConfigAge, err := cfg.MaxConfigBackupAge()
	if err != nil {
		return nil, err
	}
	if err := o.Paths.Ensure(); err != nil {
		return nil, err
	}
	release, err := config.Lock(o.Paths)
	if err != nil {
		return nil, err
	}

	db, err := store.Open(ctx, o.Paths.DBPath())
	if err != nil {
		_ = release()
		return nil, err
	}

	serverID, err := store.EnsureServer(ctx, db, o.Now().UTC())
	if err != nil {
		_ = db.Close()
		_ = release()
		return nil, err
	}

	objStore, err := objects.New(o.Paths.ObjectsDir(), db, o.Now)
	if err != nil {
		_ = db.Close()
		_ = release()
		return nil, err
	}

	vaultSvc, err := vault.Open(db, o.Paths.Data, o.Now)
	if err != nil {
		_ = db.Close()
		_ = release()
		return nil, err
	}

	authSvc := auth.New(db, o.Now)
	auditLog := audit.New(db, o.Now)
	connReg := connections.NewRegistry(db, o.Now)
	connBroker := connections.NewBroker(connReg, vaultSvc, o.Log)
	capabilities, err := permissions.LoadEmbedded()
	if err != nil {
		_ = db.Close()
		_ = release()
		return nil, err
	}
	apps, err := appdata.NewManager(o.Paths.Data, o.Now)
	if err != nil {
		_ = db.Close()
		_ = release()
		return nil, err
	}
	keys, err := snapshots.NewVaultKeySource(o.Paths.Data)
	if err != nil {
		_ = apps.Close()
		_ = db.Close()
		_ = release()
		return nil, err
	}
	gens := releases.NewStore(db, nil, o.Now)
	snapshotSvc, err := snapshots.New(snapshots.Options{
		DB: db, Objects: objStore, Apps: apps, Keys: keys, Generations: gens, Audit: auditLog, Now: o.Now,
		MaxConfigBackupAge: maxConfigAge,
	})
	if err != nil {
		_ = apps.Close()
		_ = db.Close()
		_ = release()
		return nil, err
	}
	queue := jobs.NewQueue(db, o.Now)
	provReg := providers.NewRegistry(db, o.Now)
	provSvc := &providers.Service{Reg: provReg, Secrets: vaultSvc, Log: o.Log}
	appCfgSvc := appconfig.New(db, o.Now)

	s := &Server{
		paths:             o.Paths,
		cfg:               cfg,
		log:               o.Log,
		now:               o.Now,
		ver:               o.Version,
		serverID:          serverID,
		db:                db,
		release:           release,
		auth:              authSvc,
		audit:             auditLog,
		objects:           objStore,
		vault:             vaultSvc,
		connectionsReg:    connReg,
		connectionsBroker: connBroker,
		jobsQueue:         queue,
		jobRunner:         &jobs.Runner{Queue: queue, Log: o.Log},
		permissions:       permissions.New(db, capabilities, auditLog, o.Now),
		snapshots:         snapshotSvc,
		appData:           apps,
		generations:       gens,
		providersReg:      provReg,
		providers:         provSvc,
		appConfig:         appCfgSvc,
		pairingPerIPLimit: o.PairingPerIPLimit,
	}

	scheme := s.scheme()
	s.listenAddr.Store(cfg.Listen)
	s.previewAddr.Store(cfg.PreviewListen)
	s.previewOrigin.Store(originForListen(cfg.PreviewListen, cfg.PublicURL, scheme))

	s.adminHandler = s.buildAdminHandler()
	return s, nil
}

func normalizeServerConfig(cfg config.Server) config.Server {
	def := config.DefaultServer()
	if cfg.Listen == "" {
		cfg.Listen = def.Listen
	}
	if cfg.PreviewListen == "" {
		if p, err := config.DefaultPreviewListen(cfg.Listen); err == nil {
			cfg.PreviewListen = p
		} else {
			cfg.PreviewListen = def.PreviewListen
		}
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = def.LogLevel
	}
	if cfg.Snapshots.MaxConfigBackupAge == "" {
		cfg.Snapshots.MaxConfigBackupAge = def.Snapshots.MaxConfigBackupAge
	}
	return cfg
}

func (s *Server) scheme() string {
	if s.cfg.TLSCert != "" {
		return "https"
	}
	return "http"
}

// Handler returns the admin origin HTTP handler (API + embedded console SPA).
func (s *Server) Handler() http.Handler {
	return s.adminHandler
}

// PreviewHandler returns the isolated preview origin HTTP handler (static preview assets only,
// strict CSP, no cookies, no API).
func (s *Server) PreviewHandler() http.Handler {
	return s.buildPreviewHandler()
}

// ServerID returns the stable server UUID from the servers table.
func (s *Server) ServerID() string {
	return s.serverID
}

// PreviewOrigin returns the current preview origin URL (e.g. "http://127.0.0.1:8081").
func (s *Server) PreviewOrigin() string {
	if v, ok := s.previewOrigin.Load().(string); ok {
		return v
	}
	return ""
}

// ListenAddr returns the configured or bound admin listen address.
func (s *Server) ListenAddr() string {
	if v, ok := s.listenAddr.Load().(string); ok {
		return v
	}
	return s.cfg.Listen
}

// PreviewAddr returns the configured or bound preview listen address.
func (s *Server) PreviewAddr() string {
	if v, ok := s.previewAddr.Load().(string); ok {
		return v
	}
	return s.cfg.PreviewListen
}

// Bootstrap creates the initial admin account and one-time bootstrap token if no admin exists yet.
func (s *Server) Bootstrap(ctx context.Context) (token string, created bool, err error) {
	return s.auth.Bootstrap(ctx)
}

// Close closes the database and releases the single-writer instance lock. It is safe to call more than once.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		var errs []error
		if s.appData != nil {
			if err := s.appData.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if s.db != nil {
			if err := s.db.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if s.release != nil {
			if err := s.release(); err != nil {
				errs = append(errs, err)
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// Run starts the admin and preview HTTP(S) listeners, the job runner, and the DPoP JTI purge ticker.
// It blocks until ctx is done or a listener fails unexpectedly, performs up to 30s graceful shutdown,
// and releases the database and instance lock.
func (s *Server) Run(ctx context.Context) error {
	defer func() { _ = s.Close() }()

	var tlsCfg *tls.Config
	if s.cfg.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
		if err != nil {
			return fmt.Errorf("api: load TLS keypair: %w", err)
		}
		tlsCfg = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
	}

	adminLn, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("api: listen %s: %w", s.cfg.Listen, err)
	}
	previewLn, err := net.Listen("tcp", s.cfg.PreviewListen)
	if err != nil {
		_ = adminLn.Close()
		return fmt.Errorf("api: preview listen %s: %w", s.cfg.PreviewListen, err)
	}

	s.listenAddr.Store(adminLn.Addr().String())
	s.previewAddr.Store(previewLn.Addr().String())
	s.previewOrigin.Store(originForListen(previewLn.Addr().String(), s.cfg.PublicURL, s.scheme()))

	adminSrv := &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	previewSrv := &http.Server{
		Handler:           s.PreviewHandler(),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()

	errCh := make(chan error, 3)
	var bgWG sync.WaitGroup

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		if err := s.jobRunner.Run(bgCtx); err != nil && bgCtx.Err() == nil {
			errCh <- fmt.Errorf("api: job runner: %w", err)
		}
	}()

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		s.runJTIPurge(bgCtx)
	}()

	srvWG := sync.WaitGroup{}
	serve := func(name string, srv *http.Server, ln net.Listener) {
		defer srvWG.Done()
		var err error
		if tlsCfg != nil {
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("api: %s server: %w", name, err)
		}
	}

	srvWG.Add(2)
	go serve("admin", adminSrv, adminLn)
	go serve("preview", previewSrv, previewLn)

	s.log.Info("server listening",
		"listen", adminLn.Addr().String(),
		"previewListen", previewLn.Addr().String(),
		"tls", tlsCfg != nil,
		"serverId", s.serverID,
	)

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		runErr = err
	}

	bgCancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutCancel()
	var shutErrs []error
	if err := adminSrv.Shutdown(shutCtx); err != nil {
		shutErrs = append(shutErrs, err)
	}
	if err := previewSrv.Shutdown(shutCtx); err != nil {
		shutErrs = append(shutErrs, err)
	}

	srvWG.Wait()
	bgWG.Wait()

	if runErr != nil {
		return runErr
	}
	return errors.Join(shutErrs...)
}

func (s *Server) runJTIPurge(ctx context.Context) {
	ticker := time.NewTicker(jtiPurgePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.purgeExpiredJTI(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("dpop jti purge failed", "err", err)
			}
			// RR8-002: dead enrollment rows (24h past expiry) on the same cadence.
			if _, err := pairing.Purge(ctx, s.db, s.now().UTC()); err != nil && ctx.Err() == nil {
				s.log.Warn("enrollment purge failed", "err", err)
			}
			if _, err := idempotency.Prune(ctx, s.db, s.now().UTC()); err != nil && ctx.Err() == nil {
				s.log.Warn("idempotency receipt prune failed", "err", err)
			}
		}
	}
}

func (s *Server) purgeExpiredJTI(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM dpop_jti WHERE expires_at <= ?`, store.FormatTime(s.now().UTC()))
	return err
}

func originForListen(listen, publicURL, scheme string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return scheme + "://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		if publicURL != "" {
			if u, err := url.Parse(publicURL); err == nil && u.Hostname() != "" {
				host = u.Hostname()
			}
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}
