# DPoP proof fixtures (golden)

Golden DPoP proof (RFC 9449 restricted first-party profile, ADR-0006) fixtures
shared by the Go server tests. Verified by `go test ./internal/devices -run TestDPoPFixtures`.

## Format

Each `*.json` file:

```json
{
  "proof": "<compact JWS>",
  "method": "POST",
  "htu": "https://smush.example/api/v1/enrollments/poll",
  "iat": 1767323045,
  "accessToken": "<only when the fixture is verified with an access token>",
  "expectedThumbprint": "<RFC 7638 base64url thumbprint (valid fixtures only)>",
  "expectCode": "<httpx problem code for fixtures that must be rejected>",
  "requireNonce": "<true to verify the fixture with the server nonce policy on>",
  "serverNonce": "<the nonce claim the proof carries (nonce fixtures only, for audit)>",
  "note": "<why the fixture is valid or which rule it violates>"
}
```

Verification contract: every fixture is verified with `now == iat` and a nonce
manager keyed by the test secret below. `expectedThumbprint` fixtures must verify
(and return the given thumbprint); `expectCode` fixtures must fail with exactly that
problem code. A nonce challenge is a `401` / `UNAUTHENTICATED` problem whose details
carry `error = "use_dpop_nonce"` and the nonce to retry with.

## Proof shape

Header `{typ: "dpop+jwt", alg: "ES256", jwk}`, claims `{jti, htm, htu, iat}`, plus
the optional server nonce claim `nonce` (RFC 9449 §8) and the optional `ath` when the
request carries an access token. The `nonce` claim is the only shape change the server
nonce adds; proofs without it are unchanged, which is why `proof-valid.json` and its
siblings are still verified with no nonce present (`requireNonce` omitted/false).

## htu normalization

The proof `htu` is compared against the request URL after both sides are run through
one normalisation (RFC 9449 §4.1; RFC 3986 §6.2): absolute `http(s)` URL required;
scheme and host lowercased; default ports dropped (80 for http, 443 for https), other
ports significant; path percent-escapes of unreserved characters (RFC 3986 §2.3)
decoded, so `%7E` compares equal to `~` while `%2F`/`%20` stay escaped; significant
path bytes and trailing slash preserved; query and fragment stripped. So a client may
sign `https://example.com/api/v1/x` while the server sees `HTTPS://EXAMPLE.COM:443/…`.
`proof-bad-htu.json` covers a different host; the Go table tests (`TestNormalizeHTU`
in `internal/devices`) cover the port/case/encoding vectors.

## Server nonce

Nonces are derived, not stored:

```
window = floor(unix(iat) / 300)                       # 5 minute rotation
nonce  = base64url(HMAC_SHA256(secret, "smush-dpop-nonce " + window)[0:16])
```

A proof is accepted while its `nonce` equals the nonce of the current window or of the
window before it, so clients can race a rotation; older nonces must be refused with a
challenge. The fixtures use a fixed **TEST-ONLY** secret,
`sha256("smush:test-dpop-nonce:v1:TEST ONLY")` (see `fixtureNonceSecret` in
`internal/devices/fixtures_test.go`), which is what makes
`proof-valid-nonce`/`proof-previous-nonce`/`proof-bad-nonce` reproducible. Production
nonces come from a random per-process secret or from server key material shared by
all processes of the deployment (`NewDPoPWithSecret`).

Nonce fixtures: `proof-valid-nonce.json` (current window),
`proof-previous-nonce.json` (previous window, still accepted),
`proof-bad-nonce.json` (three windows back, refused),
`proof-missing-nonce.json` (no `nonce` claim while `requireNonce` is true, refused).

## Key

All proofs are signed by a fixed **TEST-ONLY** P-256 key: private scalar `1`,
public point = the P-256 curve generator. It is not a secret, is generated in
`internal/devices/fixtures_test.go` (`fixtureKey`), and must never be used outside
tests.

`iat` is fixed at `2026-01-02T03:04:05Z` (`1767323045`) to match
`testutil.NewClock`.

## Regeneration

ECDSA signatures are randomized: regenerating rewrites the `proof` strings (the
signed claims are deterministic, the signatures are not). The fixtures only need to
verify, which the test asserts. To regenerate, run:

```
SMUSH_GENERATE_DPOP_FIXTURES=1 go test ./internal/devices -run TestDPoPFixtures
```
