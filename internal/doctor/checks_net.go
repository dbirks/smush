package doctor

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
)

// defaultServer is the loopback origin doctor probes when neither --server nor public_url is set.
const defaultServer = "http://127.0.0.1:8080"

// serverFileName names the config file in remedies (kept out of checks' import churn).
const serverFileName = config.ServerFile

// probeTimeout bounds one provider base-URL probe.
const probeTimeout = 3 * time.Second

// healthCheck measures GET <server>/healthz. Only measured results are reported (O-01).
func (e *env) healthCheck(ctx context.Context) Check {
	server := strings.TrimRight(e.opts.Server, "/")
	if server == "" {
		server = defaultServer
	}
	client := e.httpClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/healthz", nil)
	if err != nil {
		return check("health", "Server health", StatusFail, firstLine(err.Error()),
			"Set --server or public_url to a valid http(s) origin.")
	}
	resp, err := client.Do(req)
	if err != nil {
		return check("health", "Server health", StatusFail, server+"/healthz: "+firstLine(err.Error()),
			"Check server status and URL; network and firewall behavior was not measured.")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return check("health", "Server health", StatusFail, server+"/healthz answered "+resp.Status,
			"The server answered but is not healthy; check smush logs and the db check.")
	}
	return check("health", "Server health", StatusOK, server+"/healthz answered "+resp.Status, "")
}

// tlsConnectCheck handshakes with the configured origin and reports the leaf expiry. It uses the
// platform verifier: doctor never accepts a bad chain to make a check pass (S-04).
func (e *env) tlsConnectCheck(ctx context.Context) Check {
	server := strings.TrimRight(e.opts.Server, "/")
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return check("tls-connect", "TLS handshake (server URL)", StatusSkip,
			"Server URL is not an https origin ("+server+")",
			"Devices require TLS: set tls_cert/tls_key and use an https server URL.")
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	conn, err := e.opts.handshake(ctx, addr, u.Hostname())
	if err != nil {
		return check("tls-connect", "TLS handshake (server URL)", StatusFail, addr+": "+firstLine(err.Error()),
			"Check the certificate chain, the hostname in the SAN and the server TLS configuration.")
	}
	defer conn.Close()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return check("tls-connect", "TLS handshake (server URL)", StatusFail, addr+": dialer returned a non-TLS connection",
			"Report this: the tls-connect probe expects a TLS connection.")
	}
	defer tc.Close()
	state := tc.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return check("tls-connect", "TLS handshake (server URL)", StatusWarn,
			addr+": handshake ok but no leaf certificate was offered", "Serve the full chain including the leaf.")
	}
	leaf := state.PeerCertificates[0]
	detail := fmt.Sprintf("%s; leaf expires %s; %s", addr, leaf.NotAfter.UTC().Format(time.RFC3339), tlsVersionName(state.Version))
	switch {
	case e.now().After(leaf.NotAfter):
		return check("tls-connect", "TLS handshake (server URL)", StatusFail, detail+" (expired)", "Renew the certificate.")
	case e.now().Add(warnWindow).After(leaf.NotAfter):
		return check("tls-connect", "TLS handshake (server URL)", StatusWarn, detail+" (expires within 14 days)", "Renew the certificate.")
	}
	return check("tls-connect", "TLS handshake (server URL)", StatusOK, detail, "")
}

// networkChecks adds the S-04 network probes: bind address, IPv4 interfaces, port reachability,
// public URL DNS and the live TLS handshake. No firewall claim is made beyond what was measured.
func (e *env) networkChecks(ctx context.Context, cfg config.Server, cfgErr error) []Check {
	var out []Check
	if cfgErr != nil {
		return append(out, check("listen", "Listen address", StatusSkip,
			"Configuration unavailable.", "Fix the config check first."))
	}
	out = append(out, check("listen", "Listen address", StatusOK, cfg.Listen, ""))

	addresses, err := e.ipv4Addresses()
	switch {
	case err != nil:
		out = append(out, check("interfaces", "IPv4 interfaces", StatusWarn, firstLine(err.Error()),
			"Inspect local network interfaces."))
	case len(addresses) == 0:
		out = append(out, check("interfaces", "IPv4 interfaces", StatusWarn, "no IPv4 addresses found",
			"Devices reach this instance over the LAN: bring up an interface, or keep the loopback-only development bind."))
	default:
		out = append(out, check("interfaces", "IPv4 interfaces", StatusOK, strings.Join(addresses, ", "), ""))
	}

	host, port := hostPort(cfg.Listen)
	addr := net.JoinHostPort(host, port)
	d := net.Dialer{Timeout: probeTimeout}
	dctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		out = append(out, check("port", "Listen port", StatusFail, addr+": "+firstLine(err.Error()),
			"Possible causes include server status, bind address, routing, or firewall rules; firewall behavior was not measured."))
	} else {
		_ = conn.Close()
		out = append(out, check("port", "Listen port", StatusOK, addr+" accepted a TCP connection", ""))
	}

	if cfg.PublicURL == "" {
		out = append(out, check("dns", "Public URL DNS", StatusSkip, "No public URL configured.",
			"Set public_url in "+serverFileName+" so devices and the CLI share one origin."))
	} else {
		u, err := url.Parse(cfg.PublicURL)
		if err != nil || u.Hostname() == "" {
			out = append(out, check("dns", "Public URL DNS", StatusFail,
				"Invalid public URL "+cfg.PublicURL+": "+firstLine(errStr(err)),
				"Fix public_url in "+serverFileName+"."))
		} else {
			ips, err := e.resolver(ctx, u.Hostname())
			if err != nil {
				out = append(out, check("dns", "Public URL DNS", StatusFail, u.Hostname()+": "+firstLine(err.Error()),
					"Check DNS and public_url; mDNS names are resolved by the device platform, not here."))
			} else if len(ips) == 0 {
				out = append(out, check("dns", "Public URL DNS", StatusWarn, u.Hostname()+" resolved no records",
					"Check DNS and public_url."))
			} else {
				out = append(out, check("dns", "Public URL DNS", StatusOK, u.Hostname()+" -> "+strings.Join(ips, ", "), ""))
			}
		}
	}
	return append(out, e.tlsConnectCheck(ctx))
}

func (e *env) ipv4Addresses() ([]string, error) {
	if e.opts.Interfaces != nil {
		return e.opts.Interfaces()
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err == nil && ip.To4() != nil {
				out = append(out, iface.Name+": "+ip.String())
			}
		}
	}
	return out, nil
}

func (e *env) resolver(ctx context.Context, host string) ([]string, error) {
	if e.opts.LookupHost != nil {
		return e.opts.LookupHost(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

// dialProviderURL checks that one provider base URL answers. An HTTP response of any status counts as
// reachable: a 401 still proves routing and TLS. No credential is ever attached (SEC-01).
func (e *env) dialProviderURL(ctx context.Context, rawURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(rawURL, "/")+"/", nil)
	if err != nil {
		return err
	}
	resp, err := e.httpClient().Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (e *env) httpClient() *http.Client {
	if e.opts.HTTP != nil {
		return e.opts.HTTP
	}
	return &http.Client{Timeout: probeTimeout}
}

func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLSv1.3"
	case tls.VersionTLS12:
		return "TLSv1.2"
	default:
		return fmt.Sprintf("0x%04x", v)
	}
}

// hostPort splits a listen address, defaulting the port when the address carries none.
func hostPort(listen string) (host, port string) {
	h, p, err := net.SplitHostPort(listen)
	if err == nil {
		return h, p
	}
	return listen, "8080"
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
