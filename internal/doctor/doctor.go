// Package doctor performs local and network diagnostics without changing server state.
package doctor

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/version"
	_ "modernc.org/sqlite"
)

type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Remedy string `json:"remedy"`
}
type Options struct {
	Home, Server string
	Network      bool
	Assets       func() bool
	HTTP         *http.Client
}

func Run(ctx context.Context, opts Options) []Check {
	checks := []Check{}
	add := func(id, title, status, detail, remedy string) {
		checks = append(checks, Check{id, title, status, detail, remedy})
	}
	paths, err := config.ResolvePaths(opts.Home)
	cfg := config.DefaultServer()
	if err == nil {
		cfg, err = config.LoadServer(paths)
	}
	if opts.Network {
		if err != nil {
			add("config", "Server configuration", "fail", err.Error(), "Check the configuration path and server.toml.")
			return checks
		}
		add("listen", "Listen address", "ok", cfg.Listen, "")
		interfaces, e := net.Interfaces()
		var addresses []string
		if e == nil {
			for _, iface := range interfaces {
				a, _ := iface.Addrs()
				for _, v := range a {
					ip, _, e := net.ParseCIDR(v.String())
					if e == nil && ip.To4() != nil {
						addresses = append(addresses, iface.Name+": "+ip.String())
					}
				}
			}
		}
		if e != nil {
			add("interfaces", "IPv4 interfaces", "warn", e.Error(), "Inspect local network interfaces.")
		} else {
			add("interfaces", "IPv4 interfaces", "ok", strings.Join(addresses, ", "), "")
		}
		d := net.Dialer{Timeout: 2 * time.Second}
		conn, e := d.DialContext(ctx, "tcp", cfg.Listen)
		if e != nil {
			add("port", "Listen port", "fail", e.Error(), "Possible causes include server status, bind address, routing, or firewall rules; firewall behavior was not measured.")
		} else {
			conn.Close()
			add("port", "Listen port", "ok", cfg.Listen, "")
		}
		if cfg.PublicURL == "" {
			add("dns", "Public URL DNS", "skip", "No public URL configured.", "")
		} else if u, e := url.Parse(cfg.PublicURL); e != nil || u.Hostname() == "" {
			add("dns", "Public URL DNS", "fail", "Invalid public URL.", "Fix public_url in server.toml.")
		} else if ips, e := net.DefaultResolver.LookupHost(ctx, u.Hostname()); e != nil {
			add("dns", "Public URL DNS", "fail", e.Error(), "Check DNS and public_url.")
		} else {
			add("dns", "Public URL DNS", "ok", strings.Join(ips, ", "), "")
		}
		health(ctx, opts, &checks)
		return checks
	}
	add("runtime", "Runtime", "ok", fmt.Sprintf("%s %s/%s; Smush %s", runtime.Version(), runtime.GOOS, runtime.GOARCH, version.Version), "")
	if err != nil {
		add("data", "Data directory", "fail", err.Error(), "Check Smush configuration and home path.")
		add("database", "Database integrity", "skip", "Data directory unavailable.", "")
	} else {
		e := os.MkdirAll(paths.Data, 0700)
		if e == nil {
			var f *os.File
			f, e = os.CreateTemp(paths.Data, ".doctor-*")
			if e == nil {
				name := f.Name()
				e = f.Close()
				_ = os.Remove(name)
			}
		}
		if e != nil {
			add("data", "Data directory", "fail", e.Error(), "Make the data directory writable.")
		} else {
			add("data", "Data directory", "ok", paths.Data, "")
		}
		dbpath := paths.DBPath()
		if _, e = os.Stat(dbpath); os.IsNotExist(e) {
			add("database", "Database integrity", "skip", "Database is not present.", "")
		} else if e != nil {
			add("database", "Database integrity", "fail", e.Error(), "Check database permissions.")
		} else {
			u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbpath), RawQuery: "mode=ro"}
			db, e := sql.Open("sqlite", u.String())
			var result string
			if e == nil {
				e = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result)
				_ = db.Close()
			}
			if e != nil || result != "ok" {
				add("database", "Database integrity", "fail", fmt.Sprintf("%s %v", result, e), "Inspect and restore the database from a backup.")
			} else {
				add("database", "Database integrity", "ok", result, "")
			}
		}
	}
	health(ctx, opts, &checks)
	u, e := url.Parse(opts.Server)
	if e == nil && u.Scheme == "https" && u.Hostname() != "" {
		addr := u.Host
		if u.Port() == "" {
			addr = net.JoinHostPort(u.Hostname(), "443")
		}
		dialer := &net.Dialer{Timeout: 3 * time.Second}
		conn, e := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if e != nil {
			add("tls", "TLS certificate", "fail", e.Error(), "Check the certificate chain, hostname and server TLS configuration.")
		} else {
			cert := conn.ConnectionState().PeerCertificates[0]
			_ = conn.Close()
			if time.Until(cert.NotAfter) < 14*24*time.Hour {
				add("tls", "TLS certificate", "warn", "Certificate expires "+cert.NotAfter.Format(time.RFC3339), "Renew the certificate.")
			} else {
				add("tls", "TLS certificate", "ok", "Certificate expires "+cert.NotAfter.Format(time.RFC3339), "")
			}
		}
	} else {
		add("tls", "TLS certificate", "skip", "Server URL does not use HTTPS.", "")
	}
	for _, tool := range []string{"node", "pnpm", "podman"} {
		path, e := exec.LookPath(tool)
		if e != nil {
			status := "warn"
			if tool == "podman" {
				status = "skip"
			}
			add(tool, tool, status, "Not found; optional for serving.", "Install "+tool+" if needed.")
		} else {
			add(tool, tool, "ok", path, "")
		}
	}
	if opts.Assets == nil {
		add("assets", "Embedded web assets", "skip", "Asset check unavailable.", "")
	} else if opts.Assets() {
		add("assets", "Embedded web assets", "ok", "Assets present.", "")
	} else {
		add("assets", "Embedded web assets", "fail", "Assets missing.", "Build the web assets.")
	}
	return checks
}
func health(ctx context.Context, opts Options, checks *[]Check) {
	server := strings.TrimRight(opts.Server, "/")
	if server == "" {
		server = "http://127.0.0.1:8080"
	}
	c := opts.HTTP
	if c == nil {
		c = &http.Client{Timeout: 3 * time.Second}
	}
	req, e := http.NewRequestWithContext(ctx, "GET", server+"/healthz", nil)
	if e == nil {
		var resp *http.Response
		resp, e = c.Do(req)
		if e == nil {
			resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				e = fmt.Errorf("HTTP %d", resp.StatusCode)
			}
		}
	}
	if e != nil {
		*checks = append(*checks, Check{"health", "Server health", "fail", e.Error(), "Check server status and URL; network and firewall behavior was not measured."})
	} else {
		*checks = append(*checks, Check{"health", "Server health", "ok", server + "/healthz", ""})
	}
}
