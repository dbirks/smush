# Agent guide for the Smush repository

- Read `docs/ARCHITECTURE.md` first; it is the binding contract. Grep `SMUSH_IMPLEMENTATION_SPEC.md` for requirement IDs.
- Working on an app project (not this repo)? Follow `docs/AGENT-WORKFLOW.md`: serve → login → init → sdk pack/install → deploy → preview → `smush ui` evidence.
- Go: `go test ./...`, `go vet ./...`, `gofmt -l .`. TS: `pnpm install --frozen-lockfile`, `pnpm typecheck`, `pnpm test`, `pnpm lint`.
- Everything: `make verify`.
- Never commit secrets; `scripts/secret-scan.sh` runs before every push.
- Record evidence in `docs/STATUS.md`; never claim hardware or simulator results you did not observe.
