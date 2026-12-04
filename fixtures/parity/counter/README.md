# Counter parity fixture

The TEST ONLY signing seed in `internal/releases/parity_test.go` is public and
must never be used outside tests. The signer signs the SDK Counter bundle built
from `examples/counter` by `scripts/regen-sdk-fixture.sh`. To update, first
regenerate that SDK fixture, then run the parity Go test with
`SMUSH_UPDATE_PARITY=1` and `node scripts/gen-parity-trees.mjs --update`.
Copy these files to the Apple test resources afterwards. The Go test checks the
signature, bundle hash, deterministic signing bytes, and the Apple copy; the
node script without `--update` checks both mock-host trees.

Tree comparisons ignore object key order and normalize only the host-generated
`instanceId`. Node ids, handler tokens, revisions, and all props are compared.
