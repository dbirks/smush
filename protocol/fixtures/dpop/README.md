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
  "iat": 1767325445,
  "accessToken": "<only when the fixture is verified with an access token>",
  "expectedThumbprint": "<RFC 7638 base64url thumbprint (valid fixtures only)>",
  "expectCode": "<httpx problem code for fixtures that must be rejected>",
  "note": "<why the fixture is valid or which rule it violates>"
}
```

Verification contract: `expectedThumbprint` fixtures must verify (and return the
given thumbprint) when checked with `now == iat`; `expectCode` fixtures must fail
with exactly that problem code.

## Key

All proofs are signed by a fixed **TEST-ONLY** P-256 key: private scalar `1`,
public point = the P-256 curve generator. It is not a secret, is generated in
`internal/devices/fixtures_test.go` (`fixtureKey`), and must never be used outside
tests.

`iat` is fixed at `2026-01-02T03:04:05Z` (`1767325445`) to match
`testutil.NewClock`.

## Regeneration

ECDSA signatures are randomized: regenerating rewrites the `proof` strings (the
signed claims are deterministic, the signatures are not). The fixtures only need to
verify, which the test asserts. To regenerate, run:

```
SMUSH_GENERATE_DPOP_FIXTURES=1 go test ./internal/devices -run TestDPoPFixtures
```
