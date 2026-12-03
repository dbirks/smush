# Opt-in live provider test (AC-12)

`internal/providers/live_test.go::TestLiveProvider` is the only provider test that talks to a real
endpoint. It exists so the AC-12 clause "opt-in real provider test documented" has an artifact, and so a
mocked `httptest` pass is never reported as proof that a real provider works (SPEC §18, line 571:
"In CI disable external provider calls; opt-in real endpoint tests use owner's protected settings").

## Owner command

```sh
SMUSH_LIVE_PROVIDER=1 \
SMUSH_LIVE_LLM_URL=https://api.example.test/v1 \
SMUSH_LIVE_LLM_MODEL=some-small-model \
SMUSH_LIVE_API_KEY="$(your protected setting)" \
SMUSH_LIVE_STT_URL=https://api.example.test/v1 \
go test -count=1 -v -run TestLiveProvider ./internal/providers/
```

Read the key from your own protected settings (OS keychain, an `age`-decrypted file, a systemd user
environment drop-in — whatever you already use). Never put it in a shell history file, a commit or an issue.

## Environment variables

| Variable | Required | Meaning |
|---|---|---|
| `SMUSH_LIVE_PROVIDER` | yes | Must be exactly `1`; any other value (including unset) skips the test. |
| `SMUSH_LIVE_LLM_URL` | yes | OpenAI-compatible base URL for the chat call (`/v1` is appended if absent). |
| `SMUSH_LIVE_LLM_MODEL` | yes | Model name sent in the chat request and the transcription request. |
| `SMUSH_LIVE_API_KEY` | yes | Sent as `Authorization: Bearer …`; never logged, never written to a report. |
| `SMUSH_LIVE_STT_URL` | no | When set, one extra transcription of a generated 1-second silent WAV is sent here. |

Nothing else is configurable: no flags, no config file, no defaults baked into the test.

## What it does and what it proves

One tiny chat completion (`max_tokens=16`, prompt "Reply with exactly the word: ok"), and, if
`SMUSH_LIVE_STT_URL` is set, one multipart transcription of a generated silent WAV. It exercises the real
registration path (`Registry.Upsert` → `openai` driver), the real transport policy and the real response
parsers. The test uses the production SSRF-safe dialer; only the operator private-access list is widened
(`allowPrivate` + `0.0.0.0/0`, `::/0`) so a LAN or loopback endpoint is reachable from the owner's own
machine — instance-metadata, link-local, multicast and 6to4 destinations stay refused, and proxy
inheritance stays off.

## CI

CI never sets `SMUSH_LIVE_PROVIDER` or any `SMUSH_LIVE_*` variable, so under `make verify` and the
`linux-core` workflow the test reports `--- SKIP` and makes no outbound call. Because CI skips it, **no
result from this test is recorded in `docs/STATUS.md` unless the owner actually ran the command above**;
when you do run it, note the target, model and command in the status entry as observed evidence.

AC-12's second gap — "independently configurable LLM and STT aliases" — is covered offline by
`internal/providers/aliases_independent_test.go`, which runs in `make verify` and needs no secrets.
