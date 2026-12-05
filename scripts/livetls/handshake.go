package main

// Explicit TLS handshake budget for the live TLS test server
// (docs/research/watchos-livetls-flake.md §5.1).
//
// http.Server derives its TLS handshake budget from tlsHandshakeTimeout(),
// the minimum of any positive ReadHeaderTimeout, ReadTimeout or WriteTimeout
// (go1.27 src/net/http/server.go line ~965). With this server's
// ReadHeaderTimeout of 5 s that gave a cold test host only 5 s for its very
// first ClientHello: a first-touch nw_connection/CFNetwork/Security-framework
// stall in a freshly launched watchOS simulator process (18–27 s in CI runs
// 47271029010 and 47463980361) was severed with a bare TCP close — no
// close_notify — which the client reports as NSURLError -1200 /
// errSSLClosedNoNotify (-9816).
//
// handshakeListener bounds the handshake itself with an explicit budget, so
// the handshake gets its own (larger, still bounded) deadline while
// http.Server keeps the unchanged ReadHeaderTimeout and unset
// Read/WriteTimeout for everything plaintext-HTTP.

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"time"
)

// handshakeListener wraps a net.Listener whose accepted connections are
// *tls.Conn and enforces an explicit handshake budget on each of them.
//
// The wrapper deliberately does not expose ConnectionState or
// HandshakeContext: net/http only runs its own handshake (under the derived
// 5 s budget) on connections that satisfy those interfaces, so hiding them
// keeps the handshake under this file's control. Requests served through this
// listener therefore have r.TLS == nil; the handler never inspects it, and the
// pinned clients on the other side still see the real TLS session. ALPN is
// unaffected: the servers' tls.Config advertises no NextProtos, so these lanes
// speak HTTP/1.1 over TLS exactly as before.
type handshakeListener struct {
	net.Listener
	timeouts timeouts
}

func newHandshakeListener(inner net.Listener, to timeouts) net.Listener {
	return &handshakeListener{Listener: inner, timeouts: to}
}

func (l *handshakeListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &handshakeConn{Conn: c, timeouts: l.timeouts}, nil
}

// handshakeConn performs the TLS handshake under an explicit deadline the
// first time the connection is used, then restores the deadline state so
// net/http's own header/idle timeouts apply exactly as they did before.
type handshakeConn struct {
	net.Conn
	timeouts  timeouts
	handshook bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	if err := c.ensureHandshake(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *handshakeConn) Write(p []byte) (int, error) {
	if err := c.ensureHandshake(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func (c *handshakeConn) ensureHandshake() error {
	if c.handshook {
		return nil
	}
	tc, ok := c.Conn.(*tls.Conn)
	if !ok {
		return nil
	}
	if tc.ConnectionState().HandshakeComplete {
		c.handshook = true
		return nil
	}
	if err := c.Conn.SetReadDeadline(time.Now().Add(c.timeouts.handshakeTimeout)); err != nil {
		return err
	}
	// A write deadline is armed too because the server's handshake flights are
	// written from inside HandshakeContext; net/http does the same around its
	// own handshake.
	if err := c.Conn.SetWriteDeadline(time.Now().Add(c.timeouts.handshakeTimeout)); err != nil {
		return err
	}
	err := tc.HandshakeContext(context.Background())
	if err != nil {
		// Keep the "http: TLS handshake error from" prefix net/http uses, so
		// the grep in docs/research/watchos-livetls-flake.md still hits the
		// server log, and name the budget that produced it.
		log.Printf("http: TLS handshake error from %s: %v (handshake budget %s)",
			c.Conn.RemoteAddr(), err, c.timeouts.handshakeTimeout)
		return err
	}
	// Mirror net/http's post-handshake deadline restoration: the write deadline
	// goes back to unset (WriteTimeout is unset on this server) and the read
	// deadline becomes the unchanged ReadHeaderTimeout, so the handshake budget
	// cannot leak into header reads.
	if rerr := c.Conn.SetReadDeadline(time.Now().Add(c.timeouts.readHeaderTimeout)); rerr != nil {
		return rerr
	}
	if werr := c.Conn.SetWriteDeadline(time.Time{}); werr != nil {
		return werr
	}
	c.handshook = true
	return nil
}
