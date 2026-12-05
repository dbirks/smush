package pairing

// Tests for the pairing QR (AC-22): payload format and pinning, the QR encoder (known-good
// matrices, mask selection, ECC syndromes, round-trip decode), the SVG renderer and the admin
// route. The known-good matrices were produced with this encoder at mask 0 and cross-checked
// bit-for-bit against rsc.io/qr v0.2.0 (independent BSD-3 implementation) at every supported
// version and at four payload sizes per version; rsc.io/qr is not a dependency of this module.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"math/bits"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// qrMinSize is the module side of a version 1 symbol.
const qrMinSize = 17 + 4*qrMinVersion

// qrTestOpenSSLCertPEM is a throwaway self-signed ECDSA certificate produced by openssl;
// it carries no private key and no real identity (.invalid subject).
const qrTestOpenSSLCertPEM = `-----BEGIN CERTIFICATE-----
MIIBmzCCAUKgAwIBAgIUJ9/0sfpPj+mj+3PztGRXvhJjLkYwCgYIKoZIzj0EAwIw
JTEjMCEGA1UEAwwac211c2gtdGVzdC1wYWlyaW5nLmludmFsaWQwHhcNMjYxMjAz
MTI1MDI4WhcNMzcxMTE1MTI1MDI4WjAlMSMwIQYDVQQDDBpzbXVzaC10ZXN0LXBh
aXJpbmcuaW52YWxpZDBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABEVv8MPZV/1k
IQi1SE6CWDyxc0XBySYKh2O0kdQh/8LH5qV6iJIFbbEAXP656Ml//TgWoR8SFJDR
G3vXOeoEEJqjUDBOMB0GA1UdDgQWBBTQll/Wd87TFVCao12KZXJMRyq/XDAPBgNV
HRMBAf8EBTADAQH/MBwGA1UdEQQVMBOCEXNtdXNoLmV4YW1wbGUubmV0MAoGCCqG
SM49BAMCA0cAMEQCIBuhdSd0cHBzQhuIYfzrLjLGHPqeDhhgkI7V81+sbJhdAiBf
3sMwhAQ7pNH666JpL4oZrQkLTQTv8YSgb5fhkV2fcA==
-----END CERTIFICATE-----`

// qrKnownGoodV1Payload is the 12-byte byte-mode payload of the qrKnownGoodV1 fixture (sha256 818ebefb871db57f602fbfac5c410e965b53983cf3c67fbd10dd3a8af0df55b9).
const qrKnownGoodV1Payload = "smush://pair"

// qrKnownGoodV1: version 1, 21 modules per side, oracle size 21, oracle match=true.
var qrKnownGoodV1 = []string{
	"fe13f8",
	"82d208",
	"ba22e8",
	"ba02e8",
	"ba9ae8",
	"827208",
	"feabf8",
	"004000",
	"aa2890",
	"f8d3b8",
	"bfb4f8",
	"309888",
	"965548",
	"00d588",
	"fe6af8",
	"821990",
	"baa850",
	"ba2cd0",
	"ba9ec8",
	"820110",
	"fee018",
}

// qrKnownGoodV7Payload is the 108-byte byte-mode payload of the qrKnownGoodV7 fixture (sha256 8a625534134030af8c19afbc950ce152bfd61c43f6ce55b252d16dde3515f9de).
const qrKnownGoodV7Payload = "smush://pair?v=1\u0026url=https%3A%2F%2Fsmush.example.net%3A8443\u0026spki=OdXX4WOuh87rnc0F7bIVmpfATB3I5dDQ4HaoUhK1gRM"

// qrKnownGoodV7: version 7, 45 modules per side, oracle size 45, oracle match=true.
var qrKnownGoodV7 = []string{
	"fe4c0b224bf8",
	"82f088221208",
	"ba6caaa592e8",
	"ba6f12001ae8",
	"ba85bfa73ae8",
	"820b388a0208",
	"feaaaaaaabf8",
	"002ce8b8c800",
	"aa155fbcb890",
	"d87452590518",
	"c65d3ecc0c18",
	"e93e9015e4c8",
	"936abcf1a488",
	"79e873984068",
	"970779d290c8",
	"1077e3929180",
	"2efbfbdfd380",
	"c4dbb5148098",
	"9f7f338d3778",
	"d95370bd8890",
	"1fc9af9bef88",
	"a8feb8b808b0",
	"bafabab09af8",
	"b8eb98acd898",
	"dfac3ff8ffc8",
	"8c9583011408",
	"93d8e1180678",
	"71d7bc03a450",
	"5fd3aaaf8850",
	"95c0ba451670",
	"f71b9a8a1378",
	"5c694cccaf48",
	"76905e0ec5c8",
	"1cf57e8d9808",
	"0b010ba8ceb8",
	"7882a85ae208",
	"9acccfeaafa8",
	"00d248c08888",
	"fe37faf83ae8",
	"820698ebe880",
	"ba950fb9ffd8",
	"ba1df4181f58",
	"babbfe59db98",
	"827ffc929010",
	"fef98cf1e738",
}

// qrKnownGoodV10Payload is the 181-byte byte-mode payload of the qrKnownGoodV10 fixture (sha256 f0876379d4d1d4ba4be4d48c163f77abf68263089a17878a84f306f77dd0e18d).
const qrKnownGoodV10Payload = "dkry5/cjqx4:bipw3-ahov29_gnu18%fmt07.elsz6\u0026dkry5/cjqx4:bipw3-ahov29_gnu18%fmt07.elsz6\u0026dkry5/cjqx4:bipw3-ahov29_gnu18%fmt07.elsz6\u0026dkry5/cjqx4:bipw3-ahov29_gnu18%fmt07.elsz6\u0026dkry5/cjq"

// qrKnownGoodV10: version 10, 57 modules per side, oracle size 57, oracle match=true.
var qrKnownGoodV10 = []string{
	"fe6f45aff3ff3f8",
	"82cc9cb6693d208",
	"ba3cdcb6c0132e8",
	"ba0a00d0a4012e8",
	"babf6dbe77fd2e8",
	"824692e2ef3a208",
	"feaaaaaaaaaabf8",
	"00492f23dfe5800",
	"aa70fd7efbef090",
	"9c5b74514800418",
	"5fa36b2870cc418",
	"5dc7a95197bde98",
	"bff57bd6d39f698",
	"bc5a71591838418",
	"6fa2ebf010ac418",
	"59a3a94987dd880",
	"8bd5616edbbf698",
	"985e6c110018418",
	"63c338d800cc008",
	"652232cd835d898",
	"8a9d7f0ed93f698",
	"919674150398418",
	"a2ab40de034c028",
	"244a6ac803dd898",
	"4aad7f08ddbe798",
	"d11e3c10001c598",
	"efa330fe854bfa8",
	"28d062a2a3d6898",
	"5aacdf2a9db2a98",
	"c88d5c62201d898",
	"ffb930fea554fa8",
	"dcd8e2c6a3def18",
	"aa28ded68dfa718",
	"240ed8f6005c008",
	"cedcb26ecd64a20",
	"ed5ce686ab9ef10",
	"8a2c5a5e8dda708",
	"102fda16185c008",
	"e6fd6d9ecd44a28",
	"e57d2816ac1ef18",
	"8a1462568eda500",
	"1c57f6461c5c268",
	"26dd75decec4e48",
	"e955400f299af18",
	"8704325508d8540",
	"95afae479cda268",
	"a64d6ddd4cc2e48",
	"f949580cc980f18",
	"029f127ee8cafc0",
	"00a76e225cc48e8",
	"fe576babeccdac8",
	"824dda6291a8898",
	"ba9a15fef08bfc0",
	"ba246b6a5cb5af0",
	"bad46ddfd4bddc8",
	"826ad96089c8890",
	"fe9e0074e8cb058",
}

// --- payload -------------------------------------------------------------

func TestQRPayloadFormat(t *testing.T) {
	cert := qrTestCertificate(t)
	got, err := QRPayload("https://smush.example.net:8443", cert)
	if err != nil {
		t.Fatalf("QRPayload: %v", err)
	}
	parts := strings.Split(got, "&")
	if len(parts) != 3 || parts[0] != "smush://pair?v=1" || !strings.HasPrefix(parts[1], "url=") || !strings.HasPrefix(parts[2], "spki=") {
		t.Errorf("payload = %q, want v, url and spki in that order", got)
	}
	if want := "url=https%3A%2F%2Fsmush.example.net%3A8443"; len(parts) > 1 && parts[1] != want {
		t.Errorf("url parameter = %q, want %q", parts[1], want)
	}
	if len(parts) == 3 {
		if spki := parts[2][len("spki="):]; len(spki) != 43 || strings.ContainsAny(spki, "=+/") {
			t.Errorf("spki = %q, want 43 unpadded base64url characters", spki)
		}
	}
}

func TestQRPayloadURLEscaping(t *testing.T) {
	cert := qrTestCertificate(t)
	got, err := QRPayload("https://smush.example.net:8443/", cert)
	if err != nil {
		t.Fatalf("QRPayload: %v", err)
	}
	if !strings.Contains(got, "&spki=") || !strings.Contains(got, "url=https%3A%2F%2Fsmush.example.net%3A8443&") {
		t.Errorf("payload = %q, want the base URL without its trailing slash", got)
	}
	withPath, err := QRPayload("https://host.example/smush", cert)
	if err != nil {
		t.Fatalf("QRPayload with path: %v", err)
	}
	if !strings.Contains(withPath, "url=https%3A%2F%2Fhost.example%2Fsmush&") {
		t.Errorf("payload = %q, want the path escaped inside the url parameter", withPath)
	}
	if strings.Contains(withPath, "?") && strings.Count(withPath, "?") != 1 {
		t.Errorf("payload = %q, want exactly one query separator", withPath)
	}
}

func TestQRPayloadSpkiMatchesOpenSSL(t *testing.T) {
	// Generation and reference computation of the fixture certificate below:
	//   openssl ecparam -genkey -name prime256v1 -noout -out test.key
	//   openssl req -x509 -new -key test.key -out test.crt -days 4000 \
	//     -subj /CN=smush-test-pairing.invalid
	//   openssl x509 -in test.crt -pubkey -noout | openssl pkey -pubin -outform DER \
	//     | openssl dgst -sha256 -binary | basenc --base64url | tr -d '='
	const wantPin = "Wz6HDsg_LlYZukQvZZ-CC3R9j3n5NHd4yz7TVO3OYcY"
	cert := qrTestOpenSSLCertificate(t)
	got, err := QRPayload("https://smush.example.net", cert)
	if err != nil {
		t.Fatalf("QRPayload: %v", err)
	}
	if !strings.HasSuffix(got, "&spki="+wantPin) {
		t.Errorf("payload = %q, want it to end with &spki=%s", got, wantPin)
	}
	// The same digest taken from the DER public key info, as a client would pin it.
	der, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	if pin := qrSPKIPin(der); pin != wantPin {
		t.Errorf("MarshalPKIXPublicKey pin = %q, want %q", pin, wantPin)
	}
	if pin := qrSPKIPin(cert.RawSubjectPublicKeyInfo); pin != wantPin {
		t.Errorf("RawSubjectPublicKeyInfo pin = %q, want %q", pin, wantPin)
	}
}

func TestQRPayloadRequiresHTTPS(t *testing.T) {
	cert := qrTestCertificate(t)
	for _, tc := range []struct{ name, publicURL string }{
		{"empty", ""},
		{"blank", "   "},
		{"http", "http://smush.example.net:8443"},
		{"other scheme", "ftp://smush.example.net"},
		{"no host", "https://"},
		{"credentials", "https://admin:pw@smush.example.net"},
	} {
		got, err := QRPayload(tc.publicURL, cert)
		if err == nil {
			t.Errorf("%s: QRPayload(%q) = %q, want an error", tc.name, tc.publicURL, got)
			continue
		}
		if problem, ok := err.(*httpx.Problem); !ok || problem.Code != httpx.CodeInvalidArgument {
			t.Errorf("%s: error = %v, want an INVALID_ARGUMENT problem", tc.name, err)
		}
	}
}

func TestQRPayloadWithoutTLS(t *testing.T) {
	got, err := QRPayload("https://smush.example.net", nil)
	if got != "" {
		t.Errorf("payload = %q, want empty without a leaf certificate", got)
	}
	if err != ErrTLSRequired {
		t.Errorf("err = %v, want ErrTLSRequired", err)
	}
}

func TestQRPayloadCarriesNoSecrets(t *testing.T) {
	payload, err := QRPayload("https://smush.example.net:8443", qrTestCertificate(t))
	if err != nil {
		t.Fatalf("QRPayload: %v", err)
	}
	for _, forbidden := range qrSecretWords {
		if strings.Contains(strings.ToLower(payload), forbidden) {
			t.Errorf("payload %q mentions %q", payload, forbidden)
		}
	}
}

// --- encoder -------------------------------------------------------------

func TestQREncoderKnownGood(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		version int
		size    int
		want    []string
	}{
		{"v1", qrKnownGoodV1Payload, 1, 21, qrKnownGoodV1},
		{"v7", qrKnownGoodV7Payload, 7, 45, qrKnownGoodV7},
		{"v10", qrKnownGoodV10Payload, 10, 57, qrKnownGoodV10},
	} {
		sym, err := qrEncodeVersion([]byte(tc.payload), tc.version, 0)
		if err != nil {
			t.Errorf("%s: qrEncodeVersion: %v", tc.name, err)
			continue
		}
		if sym.Size != tc.size {
			t.Errorf("%s: size = %d, want %d", tc.name, sym.Size, tc.size)
			continue
		}
		got := qrMatrixHex(sym)
		if strings.Join(got, "") != strings.Join(tc.want, "") {
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("%s: row %d = %s, want %s", tc.name, i, got[i], tc.want[i])
					break
				}
			}
		}
	}
}

func TestQREncoderVersionSelection(t *testing.T) {
	prev := 0
	for v := qrMinVersion; v <= qrMaxVersion; v++ {
		capacity := qrCapacity(v)
		if capacity <= prev {
			t.Fatalf("version %d capacity %d <= previous %d", v, capacity, prev)
		}
		for _, n := range []int{prev + 1, capacity} {
			sym, err := qrEncode(qrKnownGoodV7PayloadOf(n), -1)
			if err != nil {
				t.Fatalf("payload of %d bytes: %v", n, err)
			}
			if sym.Version != v {
				t.Errorf("payload of %d bytes selected version %d, want %d", n, sym.Version, v)
			}
			if sym.Size != 17+4*v {
				t.Errorf("version %d size = %d, want %d", v, sym.Size, 17+4*v)
			}
		}
		prev = capacity
	}
	if _, err := qrEncode(qrKnownGoodV7PayloadOf(qrCapacity(qrMaxVersion)+1), -1); err != errQRTooLong {
		t.Errorf("oversized payload error = %v, want errQRTooLong", err)
	}
}

func TestQRMaskSelection(t *testing.T) {
	sym, err := qrEncode(qrKnownGoodV7Payload, -1)
	if err != nil {
		t.Fatalf("qrEncode: %v", err)
	}
	if sym.Mask < 0 || sym.Mask > 7 {
		t.Fatalf("selected mask = %d, want 0-7", sym.Mask)
	}
	penalties := [8]int{}
	seen := map[string]bool{}
	for mask := range penalties {
		trial, err := qrEncodeVersion([]byte(qrKnownGoodV7Payload), sym.Version, mask)
		if err != nil {
			t.Fatalf("mask %d: %v", mask, err)
		}
		hexed := strings.Join(qrMatrixHex(trial), "")
		if seen[hexed] {
			t.Errorf("mask %d repeats an earlier matrix; masking is not applied", mask)
		}
		seen[hexed] = true
		penalties[mask] = qrPenalty(qrTestGrid(trial))
	}
	best, bestMask := penalties[0], 0
	for mask := 1; mask < 8; mask++ {
		if penalties[mask] < best {
			best, bestMask = penalties[mask], mask
		}
	}
	if bestMask != sym.Mask {
		t.Errorf("selected mask %d (penalty %d), but mask %d scores lower at %d", sym.Mask, penalties[sym.Mask], bestMask, best)
	}
	distinct := map[int]bool{}
	for _, p := range penalties {
		distinct[p] = true
	}
	if len(distinct) < 2 {
		t.Error("every mask has the same penalty, so selection cannot be discriminating")
	}
}

func TestQRDecodeRoundTrip(t *testing.T) {
	for _, payload := range []string{qrKnownGoodV1Payload, qrKnownGoodV7Payload, qrKnownGoodV10Payload, qrKnownGoodV7PayloadOf(27)} {
		sym, err := qrEncode(payload, -1)
		if err != nil {
			t.Fatalf("qrEncode: %v", err)
		}
		if got := qrTestDecode(t, sym); got != payload {
			t.Errorf("version %d decoded %q, want %q", sym.Version, got, payload)
		}
	}
}

func TestQRSyndromesVanish(t *testing.T) {
	for _, payload := range []string{qrKnownGoodV1Payload, qrKnownGoodV7Payload, qrKnownGoodV10Payload} {
		sym, err := qrEncode(payload, -1)
		if err != nil {
			t.Fatalf("qrEncode: %v", err)
		}
		plan := qrPlansM[sym.Version]
		qrTestVersionInfo(t, sym)
		for i, block := range qrTestReadCodewords(t, sym, qrTestFormat(t, sym)) {
			if n := len(block); n != plan.ecPerBlock+qrTestDataLen(plan, i) {
				t.Fatalf("version %d block %d has %d codewords, want %d", sym.Version, i, n, plan.ecPerBlock+qrTestDataLen(plan, i))
			}
			for s := 0; s < plan.ecPerBlock; s++ {
				if v := qrTestSyndrome(block, s); v != 0 {
					t.Errorf("version %d block %d syndrome %d = %d, want 0", sym.Version, i, s, v)
					break
				}
			}
		}
	}
}

// --- SVG -----------------------------------------------------------------

func TestQRSVGStructure(t *testing.T) {
	sym, err := qrEncode(qrKnownGoodV7Payload, -1)
	if err != nil {
		t.Fatalf("qrEncode: %v", err)
	}
	svg := sym.svg(qrQuietZone)
	if !strings.HasPrefix(svg, "<svg xmlns=\"http://www.w3.org/2000/svg\"") || !strings.HasSuffix(svg, "</svg>") {
		t.Errorf("svg = %.48s..., want a standalone svg document", svg)
	}
	dim := sym.Size + 2*qrQuietZone
	for _, want := range []string{`width="` + strconv.Itoa(dim) + `"`, `height="` + strconv.Itoa(dim) + `"`, `viewBox="0 0 ` + strconv.Itoa(dim) + " " + strconv.Itoa(dim) + `"`} {
		if !strings.Contains(svg, want) {
			t.Errorf("svg lacks %s", want)
		}
	}
	if n := strings.Count(svg, "<rect "); n != 1+qrCountDark(sym) {
		t.Errorf("%d rects, want 1 background plus %d dark modules", n, qrCountDark(sym))
	}
	for _, frag := range strings.Split(svg, "<rect ")[1:] {
		if strings.HasPrefix(frag, "x=\"0\" y=\"0\"") {
			continue // the background
		}
		x, y := qrRectCoords(frag)
		if x < qrQuietZone || y < qrQuietZone || x >= sym.Size+qrQuietZone || y >= sym.Size+qrQuietZone {
			t.Errorf("rect at (%d,%d) intrudes on the quiet zone", x, y)
		}
	}
	// The rendered picture agrees with the matrix, i.e. the quiet zone offset is right.
	if got := strings.Join(qrMatrixHex(sym), ""); qrSVGHex(t, svg) != got {
		t.Error("svg does not draw the symbol matrix")
	}
}

// --- route ---------------------------------------------------------------

func TestQRRoutesShape(t *testing.T) {
	routes := QRRoutes(QROptions{PublicURL: "https://smush.example.net:8443"})
	if len(routes) != 1 {
		t.Fatalf("%d routes, want 1", len(routes))
	}
	r := routes[0]
	if r.Method != "GET" || r.Pattern != "/admin/pairing/qr" {
		t.Errorf("route = %s %s, want GET /admin/pairing/qr", r.Method, r.Pattern)
	}
	if r.Auth != httpx.AuthAdmin || r.Scope != "devices" {
		t.Errorf("route auth/scope = %v/%q, want admin/devices", r.Auth, r.Scope)
	}
	if r.Root {
		t.Error("the qr route must be mounted under /api/v1")
	}
}

func TestQRRouteRequiresAdminDevicesScope(t *testing.T) {
	handler := qrHandler(t)
	for _, tc := range []struct {
		name string
		in   *httpx.Actor
		code string
	}{
		{"anonymous", &httpx.Actor{Kind: httpx.ActorAnonymous}, httpx.CodeUnauthenticated},
		{"device", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, httpx.CodeUnauthenticated},
		{"admin without scope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"apps"}}, httpx.CodeForbidden},
		{"admin with devices", adminDevicesActor(), ""},
		{"admin superscope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"admin"}}, ""},
	} {
		rec, err := qrCall(handler, tc.in)
		if tc.code == "" {
			if err != nil {
				t.Errorf("%s: handler: %v", tc.name, err)
				continue
			}
			if rec.Code != http.StatusOK {
				t.Errorf("%s: status = %d, want 200", tc.name, rec.Code)
			}
			continue
		}
		problem, ok := err.(*httpx.Problem)
		if !ok || problem.Code != tc.code {
			t.Errorf("%s: err = %v, want problem %s", tc.name, err, tc.code)
		}
	}
}

func TestQRRouteWithoutTLSAsksForHTTPS(t *testing.T) {
	rec, err := qrCall(qrHandler(t), adminDevicesActor())
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var reply QRReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if !reply.RequiresTLS || reply.Message != QRHTTPSRequiredMessage || reply.Payload != "" || reply.SVG != "" {
		t.Errorf("reply = %+v, want requiresTls with %q and no payload or svg", reply, QRHTTPSRequiredMessage)
	}
	if !strings.Contains(rec.Body.String(), `"payload":""`) || !strings.Contains(rec.Body.String(), `"svg":""`) {
		t.Errorf("body = %s, want empty payload and svg keys present", rec.Body.String())
	}
}

func TestQRRouteWithTLSReturnsPayloadAndSVG(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := qrWriteTestKeyPair(t, dir)
	handler := QRRoutes(QROptions{PublicURL: "https://smush.example.net:8443/", TLSCertFile: certFile, TLSKeyFile: keyFile})[0].Handler

	rec, err := qrCall(handler, adminDevicesActor())
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache-control = %q, want no-store", cc)
	}
	var reply QRReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if reply.RequiresTLS || reply.Message != "" {
		t.Errorf("reply = %+v, want a code rather than the HTTPS message", reply)
	}
	cert := qrReadTestCertificate(t, certFile)
	want, err := QRPayload("https://smush.example.net:8443", cert)
	if err != nil {
		t.Fatalf("QRPayload: %v", err)
	}
	if reply.Payload != want {
		t.Errorf("payload = %q, want %q", reply.Payload, want)
	}
	if !strings.HasPrefix(reply.SVG, "<svg ") || !strings.HasSuffix(reply.SVG, "</svg>") {
		t.Errorf("svg = %.60s..., want a standalone svg document", reply.SVG)
	}
	sym, err := qrEncode(reply.Payload, -1)
	if err != nil {
		t.Fatalf("qrEncode(reply payload): %v", err)
	}
	if qrSVGHex(t, reply.SVG) != strings.Join(qrMatrixHex(sym), "") {
		t.Error("svg does not draw the matrix of the returned payload")
	}
	for _, forbidden := range qrSecretWords {
		if strings.Contains(strings.ToLower(rec.Body.String()), forbidden) {
			t.Errorf("response body mentions %q", forbidden)
		}
	}
}

func TestQRRouteMissingKeyFileFails(t *testing.T) {
	dir := t.TempDir()
	handler := QRRoutes(QROptions{
		PublicURL:   "https://smush.example.net:8443",
		TLSCertFile: dir + "/absent.pem",
		TLSKeyFile:  dir + "/absent-key.pem",
	})[0].Handler
	if _, err := qrCall(handler, adminDevicesActor()); err == nil {
		t.Fatal("handler with unreadable keypair succeeded")
	} else if problem, ok := err.(*httpx.Problem); !ok || problem.Code != httpx.CodeInternal {
		t.Errorf("err = %v, want an INTERNAL problem", err)
	}
}

func TestQRRouteUnconfiguredPublicURLFails(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := qrWriteTestKeyPair(t, dir)
	handler := QRRoutes(QROptions{PublicURL: "http://smush.example.net", TLSCertFile: certFile, TLSKeyFile: keyFile})[0].Handler
	_, err := qrCall(handler, adminDevicesActor())
	if problem, ok := err.(*httpx.Problem); !ok || problem.Code != httpx.CodeInvalidArgument {
		t.Errorf("err = %v, want an INVALID_ARGUMENT problem", err)
	}
}

// --- helpers -------------------------------------------------------------

// qrSecretWords must never appear in a pairing QR or its route response.
var qrSecretWords = []string{"token", "phrase", "secret", "private", "credential", "devicecode", "password", "apikey"}

func adminDevicesActor() *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"devices"}}
}

func qrHandler(t *testing.T) func(http.ResponseWriter, *http.Request) error {
	t.Helper()
	return QRRoutes(QROptions{PublicURL: "https://smush.example.net:8443"})[0].Handler
}

func qrCall(h func(http.ResponseWriter, *http.Request) error, actor *httpx.Actor) (*httptest.ResponseRecorder, error) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/admin/pairing/qr", nil)
	return rec, h(rec, r.WithContext(httpx.WithActor(r.Context(), actor)))
}

func qrSPKIPin(der []byte) string {
	sum := sha256.Sum256(der)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// qrKnownGoodV7PayloadOf returns a byte-mode payload of exactly n characters.
func qrKnownGoodV7PayloadOf(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789-:/&.%_"
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alphabet[(i*7+3)%len(alphabet)])
	}
	return b.String()
}

// qrMatrixHex renders a symbol as one hex string per row, MSB first.
func qrMatrixHex(sym *qrSymbol) []string {
	out := make([]string, 0, sym.Size)
	for y := 0; y < sym.Size; y++ {
		out = append(out, qrRowHex(sym.Dark[y]))
	}
	return out
}

// qrRowHex renders one module row as hex digits, MSB first, zero-padded to a nibble.
func qrRowHex(row []bool) string {
	var hexed strings.Builder
	var nib strings.Builder
	for _, dark := range row {
		if dark {
			nib.WriteByte('1')
		} else {
			nib.WriteByte('0')
		}
		if nib.Len() == 4 {
			hexed.WriteString(qrHexDigit(nib.String()))
			nib.Reset()
		}
	}
	if nib.Len() > 0 {
		for nib.Len() < 4 {
			nib.WriteByte('0')
		}
		hexed.WriteString(qrHexDigit(nib.String()))
	}
	return hexed.String()
}

func qrHexDigit(nib string) string {
	v := 0
	for _, c := range nib {
		v = v*2 + int(c-'0')
	}
	return strconv.FormatInt(int64(v), 16)
}

func qrCountDark(sym *qrSymbol) int {
	n := 0
	for y := 0; y < sym.Size; y++ {
		for x := 0; x < sym.Size; x++ {
			if sym.Dark[y][x] {
				n++
			}
		}
	}
	return n
}

// qrRectCoords reads the x/y of one <rect ...> fragment.
func qrRectCoords(frag string) (int, int) {
	field := func(key string) int {
		i := strings.Index(frag, key)
		if i < 0 {
			return -1
		}
		rest := frag[i+len(key):]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			return -1
		}
		v, err := strconv.Atoi(rest[:j])
		if err != nil {
			return -1
		}
		return v
	}
	return field(`x="`), field(`y="`)
}

// qrSVGHex reads back an svg produced by qrSymbol.svg as the concatenated hex rows.
func qrSVGHex(t *testing.T, svg string) string {
	t.Helper()
	dim := 0
	if i := strings.Index(svg, `viewBox="0 0 `); i >= 0 {
		rest := svg[i+len(`viewBox="0 0 `):]
		head, _, _ := strings.Cut(rest, `"`)
		w, _, _ := strings.Cut(head, " ")
		dim, _ = strconv.Atoi(w)
	}
	if dim == 0 {
		t.Fatal("svg has no usable viewBox")
	}
	size := dim - 2*qrQuietZone
	if size < qrMinSize {
		t.Fatalf("svg viewBox implies %d modules, too small for a QR symbol", size)
	}
	grid := make([][]bool, size)
	for i := range grid {
		grid[i] = make([]bool, size)
	}
	for _, frag := range strings.Split(svg, "<rect ")[1:] {
		x, y := qrRectCoords(frag)
		if x == 0 && y == 0 && strings.Contains(frag, `fill="#ffffff"`) {
			continue // background
		}
		if x < qrQuietZone || y < qrQuietZone || x-qrQuietZone >= size || y-qrQuietZone >= size {
			t.Fatalf("rect at (%d,%d) outside the %d module symbol area", x, y, size)
		}
		grid[y-qrQuietZone][x-qrQuietZone] = true
	}
	var b strings.Builder
	for y := 0; y < size; y++ {
		b.WriteString(qrRowHex(grid[y]))
	}
	return b.String()
}

// qrTestGrid wraps a finished symbol as a grid so the production penalty function can score it.
func qrTestGrid(sym *qrSymbol) *qrGrid {
	g := qrNewGrid(sym.Size)
	for y := 0; y < sym.Size; y++ {
		copy(g.dark[y], sym.Dark[y])
	}
	return g
}

func qrTestDataLen(plan qrBlockPlan, block int) int {
	if block < plan.group1Count {
		return plan.group1Data
	}
	return plan.group2Data
}

// --- test-only QR decoder -------------------------------------------------

// qrTestDecode reads a finished symbol back with the decoder helpers below and returns its
// byte-mode payload. It verifies the format information, the version information of
// versions 7+ and the ECC syndromes on the way, so the encoder cannot agree with itself.
func qrTestDecode(t *testing.T, sym *qrSymbol) string {
	t.Helper()
	mask := qrTestFormat(t, sym)
	qrTestVersionInfo(t, sym)
	plan := qrPlansM[sym.Version]
	blocks := qrTestReadCodewords(t, sym, mask)

	data := make([]byte, 0, plan.dataWords())
	pos := 0
	for _, block := range blocks {
		data = append(data, block[:len(block)-plan.ecPerBlock]...)
		pos += len(block)
	}
	if pos == 0 {
		t.Fatal("decoder read no blocks")
	}
	bits := make([]bool, len(data)*8)
	for i := range data {
		for j := 0; j < 8; j++ {
			bits[i*8+j] = data[i]&(1<<uint(7-j)) != 0
		}
	}
	read := func(n int) int {
		v := 0
		for i := 0; i < n; i++ {
			if len(bits) == 0 {
				t.Fatal("payload bits exhausted")
			}
			if bits[0] {
				v |= 1 << uint(n-1-i)
			}
			bits = bits[1:]
		}
		return v
	}
	if mode := read(4); mode != qrModeByte {
		t.Fatalf("mode indicator = %d, want byte mode (%d)", mode, qrModeByte)
	}
	count := read(qrCharCountBits(sym.Version))
	if count > len(data)-1 {
		t.Fatalf("character count %d exceeds the %d data codewords", count, plan.dataWords())
	}
	var out []byte
	for i := 0; i < count; i++ {
		out = append(out, byte(read(8)))
	}
	return string(out)
}

// qrTestFormat reads both format-information copies, checks their BCH remainder, requires
// level M and returns the data mask from the five information bits.
func qrTestFormat(t *testing.T, sym *qrSymbol) int {
	t.Helper()
	bit := func(x, y int) int {
		if sym.Dark[y][x] {
			return 1
		}
		return 0
	}
	copies := [2]int{
		func() int {
			v := 0
			for i := 0; i < 15; i++ {
				x, y := 8, i
				switch {
				case i == 6:
					x, y = 8, 7
				case i == 7:
					x, y = 8, 8
				case i == 8:
					x, y = 7, 8
				case i > 8:
					x, y = 14-i, 8
				}
				v |= bit(x, y) << uint(i)
			}
			return v
		}(),
		func() int {
			v := 0
			for i := 0; i < 15; i++ {
				x, y := sym.Size-1-i, 8
				if i >= 8 {
					x, y = 8, sym.Size-15+i
				}
				v |= bit(x, y) << uint(i)
			}
			return v
		}(),
	}
	for i, raw := range copies {
		c := raw ^ qrFormatMask
		if rem := qrTestBCH(c, 10, 0x537); rem != 0 {
			t.Fatalf("format copy %d fails its BCH check: remainder %010b", i, rem)
		}
		if level := (c >> 13) & 0x3; level != 0 {
			t.Fatalf("format copy %d says ECC level %02b, want 00 (M)", i, level)
		}
		copies[i] = (c >> 10) & 0x7 // the five data bits are level plus mask
	}
	if copies[0] != copies[1] {
		t.Fatalf("format copies disagree: mask %d vs mask %d", copies[0], copies[1])
	}
	return copies[0]
}

// qrTestVersionInfo reads both version-information copies of versions 7+.
func qrTestVersionInfo(t *testing.T, sym *qrSymbol) {
	t.Helper()
	if sym.Version < 7 {
		return
	}
	bit := func(x, y int) int {
		if sym.Dark[y][x] {
			return 1
		}
		return 0
	}
	v := 0
	for i := 0; i < 18; i++ {
		a, b := sym.Size-11+i%3, i/3
		if bit(b, a) != bit(a, b) {
			t.Fatalf("version information copies disagree at bit %d", i)
		}
		v |= bit(b, a) << uint(i)
	}
	if rem := qrTestBCH(v, 12, 0x1F25); rem != 0 {
		t.Fatalf("version information fails its BCH check: remainder %012b", rem)
	}
	if got := v >> 12; got != sym.Version {
		t.Errorf("version information says %d, symbol says %d", got, sym.Version)
	}
}

// qrTestBCH returns the remainder of codeword divided by the generator of degree deg.
func qrTestBCH(codeword int, deg int, generator int) int {
	for i := bits.Len(uint(codeword)) - 1; i >= deg; i-- {
		if codeword&(1<<uint(i)) != 0 {
			codeword ^= generator << uint(i-deg)
		}
	}
	return codeword & ((1 << uint(deg)) - 1)
}

// qrTestReadCodewords undoes the mask, reads the data area in the zigzag order and
// de-interleaves it back into per-block data+EC codeword streams.
func qrTestReadCodewords(t *testing.T, sym *qrSymbol, mask int) [][]byte {
	t.Helper()
	plan := qrPlansM[sym.Version]
	// Function modules depend only on the version, so a decoder derives the same map.
	fn := qrNewGrid(sym.Size)
	fn.drawFunctionPatterns(sym.Version)

	mf := qrMaskFuncs[mask]
	wanted := plan.totalWords() * 8
	bits := make([]bool, 0, wanted)
	up := true
	for col := sym.Size - 1; col > 0 && len(bits) < wanted; col -= 2 {
		if col == 6 {
			col--
		}
		for row := 0; row < sym.Size && len(bits) < wanted; row++ {
			y := row
			if up {
				y = sym.Size - 1 - row
			}
			for c := 0; c < 2; c++ {
				x := col - c
				if fn.reserved[y][x] {
					continue
				}
				bits = append(bits, sym.Dark[y][x] != mf(y, x))
				if len(bits) == wanted {
					break
				}
			}
		}
		up = !up
	}
	if len(bits) != wanted {
		t.Fatalf("read %d data bits, want %d", len(bits), wanted)
	}
	codewords := make([]byte, plan.totalWords())
	for i := range codewords {
		var b byte
		for j := 0; j < 8; j++ {
			if bits[i*8+j] {
				b |= 1 << uint(7-j)
			}
		}
		codewords[i] = b
	}

	blocks := make([][]byte, plan.group1Count+plan.group2Count)
	for i := range blocks {
		blocks[i] = make([]byte, qrTestDataLen(plan, i)+plan.ecPerBlock)
	}
	pos := 0
	maxData := plan.group1Data
	if plan.group2Count > 0 && plan.group2Data > maxData {
		maxData = plan.group2Data
	}
	for i := 0; i < maxData; i++ {
		for b := range blocks {
			if i < qrTestDataLen(plan, b) {
				blocks[b][i] = codewords[pos]
				pos++
			}
		}
	}
	for i := 0; i < plan.ecPerBlock; i++ {
		for b := range blocks {
			blocks[b][qrTestDataLen(plan, b)+i] = codewords[pos]
			pos++
		}
	}
	if pos != len(codewords) {
		t.Fatalf("de-interleaved %d of %d codewords", pos, len(codewords))
	}
	return blocks
}

// qrTestSyndrome evaluates a block's codeword polynomial at alpha^index using test-local
// GF(256) arithmetic (bit-by-bit multiplication, not the encoder's log tables).
func qrTestSyndrome(block []byte, index int) byte {
	alpha := byte(2)
	step := byte(1)
	for i := 0; i < index; i++ {
		step = qrTestGFMul(step, alpha)
	}
	sum := byte(0)
	for _, c := range block {
		sum = qrTestGFMul(sum, step) ^ c
	}
	return sum
}

func qrTestGFMul(x, y byte) byte {
	z := 0
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11D)
		z ^= int((y>>uint(i))&1) * int(x)
	}
	return byte(z)
}

// qrTestCertificate, qrWriteTestKeyPair and qrTestOpenSSLCertificate supply fake test keys.
// Nothing here is a real credential: the certificates are self-signed for .invalid names.

func qrTestCertificate(t *testing.T) *x509.Certificate {
	t.Helper()
	certFile, _ := qrWriteTestKeyPair(t, t.TempDir())
	return qrReadTestCertificate(t, certFile)
}

func qrReadTestCertificate(t *testing.T, certFile string) *x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("read test certificate: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatalf("%s is not PEM", certFile)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse test certificate: %v", err)
	}
	return cert
}

// qrWriteTestKeyPair writes a throwaway self-signed keypair and returns cert and key paths.
func qrWriteTestKeyPair(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "smush-test-pairing.invalid"},
		DNSNames:     []string{"smush.example.net"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certFile := dir + "/smush.test.pem"
	keyFile := dir + "/smush.test.key.pem"
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	pk, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: pk}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

// qrTestOpenSSLCertificate parses the fixed openssl-produced certificate whose SPKI digest
// is asserted in TestQRPayloadSpkiMatchesOpenSSL.
func qrTestOpenSSLCertificate(t *testing.T) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(qrTestOpenSSLCertPEM))
	if block == nil {
		t.Fatal("embedded openssl certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse embedded certificate: %v", err)
	}
	if cert.Subject.CommonName != "smush-test-pairing.invalid" {
		t.Fatalf("embedded certificate subject = %q", cert.Subject.CommonName)
	}
	return cert
}
