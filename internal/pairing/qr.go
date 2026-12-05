package pairing

// Pairing QR (AC-22, software half). The QR carries discovery information only: where the
// server lives and which leaf key to trust. It never carries a token, phrase, private key
// or device credential — the phone still runs the RFC 8628-style phrase flow afterwards.

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// Pairing QR wire format:
//
//	smush://pair?v=1&url=<urlencoded https base URL>&spki=<base64url sha256 leaf SPKI>
//
// &spki is absent when TLS is not configured, in which case the console shows a message
// instead of a code.
const (
	QRScheme   = "smush"
	QRVersion  = 1
	QRHostPath = "pair"

	// QRHTTPSRequiredMessage is shown in the console instead of a QR code.
	QRHTTPSRequiredMessage = "Pairing requires HTTPS; configure TLS first"
)

// qrQuietZone is the required light border around the symbol, in modules.
const qrQuietZone = 4

// ErrTLSRequired means the server has no TLS keypair, so there is nothing to pin in a QR.
var ErrTLSRequired = errors.New("pairing: TLS is not configured; pairing QR requires HTTPS")

// QRPayload builds the pairing QR text for publicURL, pinned to the leaf certificate's
// SubjectPublicKeyInfo hash. It returns ErrTLSRequired when leafCert is nil and an
// httpx problem when publicURL is missing or not an HTTPS base URL.
func QRPayload(publicURL string, leafCert *x509.Certificate) (string, error) {
	if leafCert == nil {
		return "", ErrTLSRequired
	}
	base, err := qrNormalizeURL(publicURL)
	if err != nil {
		return "", err
	}
	spki := leafCert.RawSubjectPublicKeyInfo
	if len(spki) == 0 {
		derived, err := x509.MarshalPKIXPublicKey(leafCert.PublicKey)
		if err != nil {
			return "", httpx.Errorf(httpx.CodeInternal, "pairing: leaf certificate has no usable SubjectPublicKeyInfo: %v", err)
		}
		spki = derived
	}
	sum := sha256.Sum256(spki)
	pin := base64.RawURLEncoding.EncodeToString(sum[:])
	return fmt.Sprintf("%s://%s?v=%d&url=%s&spki=%s", QRScheme, QRHostPath, QRVersion, url.QueryEscape(base), pin), nil
}

// qrNormalizeURL validates the configured public base URL and returns it without a
// trailing slash. Only HTTPS origins are pairable.
func qrNormalizeURL(publicURL string) (string, error) {
	if strings.TrimSpace(publicURL) == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "server public_url is not configured; set it to the HTTPS base URL devices reach")
	}
	u, err := url.Parse(strings.TrimSpace(publicURL))
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "server public_url %q: %v", publicURL, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "server public_url %q must be an https URL with a host", publicURL)
	}
	if u.User != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "server public_url %q must not contain credentials", publicURL)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// QROptions configures the pairing QR route. It is read-only configuration; the leaf
// certificate is loaded from disk on demand so the route can be mounted before Run()
// loads the keypair.
type QROptions struct {
	PublicURL   string
	TLSCertFile string
	TLSKeyFile  string
}

// QRRoutes returns the admin pairing-QR route (AuthAdmin, scope devices).
func QRRoutes(o QROptions) []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/admin/pairing/qr", Auth: httpx.AuthAdmin, Scope: "devices", Handler: o.handleQR},
	}
}

// handleQR: GET /admin/pairing/qr.
func (o QROptions) handleQR(w http.ResponseWriter, r *http.Request) error {
	if _, err := adminActor(r); err != nil {
		return err
	}
	leaf, err := o.leafCert()
	if err == nil && leaf != nil {
		return o.writeQR(w, leaf)
	}
	if err == nil || errors.Is(err, ErrTLSRequired) {
		// No keypair configured: the console shows the message instead of a code.
		return httpx.WriteJSON(w, http.StatusOK, QRReply{RequiresTLS: true, Message: QRHTTPSRequiredMessage})
	}
	return httpx.Errorf(httpx.CodeInternal, "load TLS keypair for pairing QR: %v", err)
}

// writeQR builds the payload for a configured leaf certificate and renders the symbol.
func (o QROptions) writeQR(w http.ResponseWriter, leaf *x509.Certificate) error {
	payload, err := QRPayload(o.PublicURL, leaf)
	if err != nil {
		if problem, ok := err.(*httpx.Problem); ok {
			return problem
		}
		return httpx.Errorf(httpx.CodeInternal, "%v", err)
	}
	sym, err := qrEncode(payload, -1)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "encode pairing QR: %v", err)
	}
	return httpx.WriteJSON(w, http.StatusOK, QRReply{
		Payload:     payload,
		SVG:         sym.svg(qrQuietZone),
		Version:     sym.Version,
		Mask:        sym.Mask,
		PublicURL:   strings.TrimRight(o.PublicURL, "/"),
		RequiresTLS: false,
	})
}

// svg renders the symbol as a standalone SVG document: one <rect> per dark module on a
// white background, plus the quiet zone.

// svg renders the symbol as a standalone SVG document: one <rect> per dark module on a
// white background, plus the quiet zone.
func (s *qrSymbol) svg(quiet int) string {
	dim := s.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, "<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"%d\" height=\"%d\" ", dim, dim)
	fmt.Fprintf(&b, "viewBox=\"0 0 %d %d\" shape-rendering=\"crispEdges\" ", dim, dim)
	fmt.Fprintf(&b, "role=\"img\" aria-label=\"Smush pairing QR code\">")
	fmt.Fprintf(&b, "<rect x=\"0\" y=\"0\" width=\"%d\" height=\"%d\" fill=\"#ffffff\"/>", dim, dim)
	for y := 0; y < s.Size; y++ {
		for x := 0; x < s.Size; x++ {
			if !s.Dark[y][x] {
				continue
			}
			fmt.Fprintf(&b, "<rect x=\"%d\" y=\"%d\" width=\"1\" height=\"1\" fill=\"#000000\"/>", x+quiet, y+quiet)
		}
	}
	b.WriteString("</svg>")
	return b.String()
}

// QRReply is the GET /admin/pairing/qr response. payload and svg are empty when
// requiresTls is true; message then explains why there is no code. Exported as a pure rename of
// the former package-private qrReply, no behaviour change, so internal/api can pin its JSON tags
// against the PairingQR schema in api/openapi.json.
type QRReply struct {
	Payload     string `json:"payload"`
	SVG         string `json:"svg"`
	Version     int    `json:"version,omitempty"`
	Mask        int    `json:"mask,omitempty"`
	PublicURL   string `json:"publicUrl,omitempty"`
	RequiresTLS bool   `json:"requiresTls"`
	Message     string `json:"message,omitempty"`
}

// leafCert loads the configured TLS leaf certificate.
func (o QROptions) leafCert() (*x509.Certificate, error) {
	if o.TLSCertFile == "" || o.TLSKeyFile == "" {
		return nil, ErrTLSRequired
	}
	cert, err := tls.LoadX509KeyPair(o.TLSCertFile, o.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("pairing: %w", err)
	}
	if cert.Leaf != nil {
		return cert.Leaf, nil
	}
	return x509.ParseCertificate(cert.Certificate[0])
}
