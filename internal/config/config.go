package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ServerFile is the name of the non-secret server configuration file inside Paths.Config.
const ServerFile = "server.toml"

// DefaultListen is the loopback-only default bind address (S-01).
const DefaultListen = "127.0.0.1:8080"

// Bounds for snapshots.max_config_backup_age (ADR-0024). The default matches
// snapshots.DefaultMaxConfigBackupAge; the limits keep a typo from silently disabling the restore
// age guard (under 1h) or from turning it into a 10-year loophole (over 8760h).
const (
	DefaultMaxConfigBackupAge = "720h"
	MinConfigBackupAgeBound   = time.Hour
	MaxConfigBackupAgeBound   = 8760 * time.Hour
)

// Server is the contents of <config>/server.toml. Secrets never live here: they are in the vault / key
// directory (S-02).
type Server struct {
	Listen          string `toml:"listen"`         // host:port for the control + preview admin origin
	PreviewListen   string `toml:"preview_listen"` // separate origin for sandboxed preview content (W-02)
	TLSCert         string `toml:"tls_cert"`       // PEM certificate file
	TLSKey          string `toml:"tls_key"`        // PEM private key file
	PublicURL       string `toml:"public_url"`     // base URL devices use, e.g. https://10.0.0.54:8443
	DevInsecureHTTP bool   `toml:"dev_insecure_http"`
	LogLevel        string `toml:"log_level"`

	// Snapshots is the [snapshots] table of the backup/restore service settings.
	Snapshots Snapshots `toml:"snapshots"`
}

// Snapshots is the [snapshots] table of <config>/server.toml.
type Snapshots struct {
	// MaxConfigBackupAge bounds how old a configuration backup may be and still restore without the
	// explicit allowOld override (ADR-0024). A Go duration string (e.g. "24h", "720h"); empty means
	// DefaultMaxConfigBackupAge. Must be between 1h and 8760h (one year) inclusive.
	MaxConfigBackupAge string `toml:"max_config_backup_age"`
}

// DefaultServer returns the configuration used when server.toml is absent or omits keys.
func DefaultServer() Server {
	preview, err := DefaultPreviewListen(DefaultListen)
	if err != nil {
		preview = DefaultListen
	}
	return Server{
		Listen:        DefaultListen,
		PreviewListen: preview,
		LogLevel:      "info",
		Snapshots:     Snapshots{MaxConfigBackupAge: DefaultMaxConfigBackupAge},
	}
}

// ParseMaxConfigBackupAge parses a snapshots.max_config_backup_age duration string and enforces the
// 1h..8760h bounds. An empty value returns the default.
func ParseMaxConfigBackupAge(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		v = DefaultMaxConfigBackupAge
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("config: snapshots.max_config_backup_age %q is not a Go duration (for example \"24h\" or \"720h\"): %w", v, err)
	}
	if d < MinConfigBackupAgeBound || d > MaxConfigBackupAgeBound {
		return 0, fmt.Errorf("config: snapshots.max_config_backup_age %q is out of range: must be at least %s and at most %s "+
			"(the config-restore age guard cannot be disabled or stretched beyond one year, see ADR-0024)",
			v, MinConfigBackupAgeBound, MaxConfigBackupAgeBound)
	}
	return d, nil
}

// MaxConfigBackupAge returns the parsed snapshots.max_config_backup_age bound (the default when unset).
// An unset or zero-valued Snapshots table validates and parses like the default, so callers that got
// the Server from Validate may parse again without expecting an error.
func (s Server) MaxConfigBackupAge() (time.Duration, error) {
	return ParseMaxConfigBackupAge(s.Snapshots.MaxConfigBackupAge)
}

// LoadServer reads <config>/server.toml. A missing file yields the defaults; unknown keys or malformed TOML
// are errors so operators find out at startup.
func LoadServer(p Paths) (Server, error) {
	def := DefaultServer()
	path := filepath.Join(p.Config, ServerFile)
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return def, nil
	case err != nil:
		return Server{}, fmt.Errorf("config: read %s: %w", path, err)
	}
	var cfg Server
	md, err := toml.Decode(string(b), &cfg)
	if err != nil {
		return Server{}, fmt.Errorf("config: parse %s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		keys := make([]string, 0, len(unknown))
		for _, k := range unknown {
			keys = append(keys, k.String())
		}
		return Server{}, fmt.Errorf("config: %s: unknown key(s): %s", path, strings.Join(keys, ", "))
	}
	// Empty string means "not set": an explicit tls_cert is kept, a missing listen gets the default.
	if cfg.Listen == "" {
		cfg.Listen = def.Listen
	}
	if cfg.PreviewListen == "" {
		preview, err := DefaultPreviewListen(cfg.Listen)
		if err != nil {
			return Server{}, fmt.Errorf("config: %s: %w", path, err)
		}
		cfg.PreviewListen = preview
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = def.LogLevel
	}
	if cfg.Snapshots.MaxConfigBackupAge == "" {
		cfg.Snapshots.MaxConfigBackupAge = def.Snapshots.MaxConfigBackupAge
	}
	return cfg, nil
}

// Validate reports configuration that would expose a cleartext control or preview API beyond the
// loopback interface. Empty listen addresses fall back to the defaults, so a partially filled Server
// validates like the loaded one.
func (s Server) Validate() error {
	listen := s.Listen
	if listen == "" {
		listen = DefaultListen
	}
	preview := s.PreviewListen
	if preview == "" {
		derived, err := DefaultPreviewListen(listen)
		if err != nil {
			return err
		}
		preview = derived
	}
	host, _, err := splitHostPort("listen", listen)
	if err != nil {
		return err
	}
	previewHost, _, err := splitHostPort("preview_listen", preview)
	if err != nil {
		return err
	}
	if (s.TLSCert == "") != (s.TLSKey == "") {
		return fmt.Errorf("config: tls_cert and tls_key must be set together (got tls_cert=%q tls_key=%q)",
			s.TLSCert, s.TLSKey)
	}
	tls := s.TLSCert != ""
	if !loopbackHost(host) && !tls && !s.DevInsecureHTTP {
		return fmt.Errorf("config: listen address %s is not loopback and TLS is not configured; "+
			"set tls_cert and tls_key (devices require TLS, see S-01), or dev_insecure_http = true for development only",
			listen)
	}
	// The preview origin serves sandboxed app content on its own port and is reachable from
	// devices too, so it gets the same rule (M1-R-010): a non-loopback cleartext preview bind
	// is only allowed with TLS or the explicit development opt-in.
	if !loopbackHost(previewHost) && !tls && !s.DevInsecureHTTP {
		return fmt.Errorf("config: preview_listen address %s is not loopback and TLS is not configured; "+
			"set tls_cert and tls_key (devices require TLS, see S-01), or dev_insecure_http = true for development only",
			preview)
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil {
			return fmt.Errorf("config: public_url %q: %w", s.PublicURL, err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("config: public_url %q must be an http(s) URL", s.PublicURL)
		}
		if u.Host == "" {
			return fmt.Errorf("config: public_url %q has no host", s.PublicURL)
		}
		if u.User != nil {
			return fmt.Errorf("config: public_url %q must not contain credentials", s.PublicURL)
		}
		if u.Scheme == "http" && !s.DevInsecureHTTP {
			return fmt.Errorf("config: public_url %q is cleartext; set dev_insecure_http = true (development only) or use https", s.PublicURL)
		}
	}
	if s.LogLevel != "" {
		var lvl slog.Level
		if err := lvl.UnmarshalText([]byte(s.LogLevel)); err != nil {
			return fmt.Errorf("config: log_level %q: %w", s.LogLevel, err)
		}
	}
	if _, err := ParseMaxConfigBackupAge(s.Snapshots.MaxConfigBackupAge); err != nil {
		return err
	}
	return nil
}

func splitHostPort(field, addr string) (host, port string, err error) {
	if addr == "" {
		return "", "", fmt.Errorf("config: %s must not be empty", field)
	}
	host, port, err = net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("config: %s %q must be a host:port address: %w", field, addr, err)
	}
	if host == "" {
		host = "0.0.0.0" // ":8080" binds every interface
	}
	return host, port, nil
}

// loopbackHost reports whether host only accepts connections from this machine. Unspecified addresses
// (0.0.0.0, ::, "") are not loopback.
func loopbackHost(host string) bool {
	switch host {
	case "localhost":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// DefaultPreviewListen derives the default preview bind address from listen: same host, port+1.
func DefaultPreviewListen(listen string) (string, error) {
	host, port, err := splitHostPort("listen", listen)
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return "", fmt.Errorf("config: listen %q must use a numeric port: %w", listen, err)
	}
	if n < 1 || n >= 65535 {
		return "", fmt.Errorf("config: listen %q: no room for a preview port above %d", listen, n)
	}
	return net.JoinHostPort(host, strconv.Itoa(n+1)), nil
}
