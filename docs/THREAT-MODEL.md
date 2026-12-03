# Threat model

Trust boundaries A–G are defined in the spec §2. This file is updated with each milestone; every threat lists
mitigations, the tests that cover them, and residual risk.

| Threat (SEC-04) | Boundary | Mitigation | Tests | Residual risk / status |
|---|---|---|---|---|
| Malicious generated app code | C | per-app QuickJS runtime, capability broker, quotas, no std/os | pending | open |
| Vulnerable packages | C | lockfile, frozen install, --ignore-scripts, import policy | pending | open |
| JS engine escape | C | engine pinned, sandbox escape tests, no native loading | pending | open |
| Compromised server | B/G | release signatures pinned at enrollment; devices verify | pending | open |
| Stolen device | B | revocation per request, key-bound tokens, local wipe | pending | open |
| Replayed token / DPoP proof | B | jti replay cache, iat skew, ath binding, refresh reuse detection | pending | open |
| Expired / reused pairing | B | single-use transactional redemption, 5 min expiry, rate limits | pending | open |
| Downgrade / replay of releases | B | monotonic deployment sequence, signature over manifest | pending | open |
| SSRF via connections | F | allowlisted origins, validated dialer, no redirects escape | pending | open |
| Container escape (OCI) | D | rootless, no privileges, dropped caps, optional | pending | open |
| Cross-app leakage | C | server-derived app context, per-app DB namespaces | pending | open |
| XSS / CSRF on console | A/E | text-only rendering, CSRF tokens, preview on separate origin | pending | open |
| Log leakage | A | redaction, no secrets/tokens/audio in logs | pending | open |
| Debug misuse | A | time-limited, app-scoped, approved, no prod eval | pending | open |
| Zip bombs / disk exhaustion | C | size limits, quotas, object GC | pending | open |
