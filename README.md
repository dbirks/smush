# Smush

**Keeping software soft.** Smush is a self-hosted personal application platform: one Go server, one native host
per device (Apple Watch first, then iPhone and Android, plus a browser preview), and many small user-owned
JavaScript/TypeScript mini-apps written by you or any coding agent.

Status: under active development — see [docs/STATUS.md](docs/STATUS.md) for what is implemented and verified.
Nothing here is published to package registries or app stores.

- Spec: [SMUSH_IMPLEMENTATION_SPEC.md](SMUSH_IMPLEMENTATION_SPEC.md)
- Architecture contract: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- Decisions: [docs/DECISIONS.md](docs/DECISIONS.md)

## Agent quickstart

An AI coding agent goes from nothing to a deployed app it can inspect and fix with:
`smush serve` → `smush login --bootstrap` → `smush init` → `smush sdk pack` / `sdk install` →
`pnpm install --ignore-workspace` → `smush deploy .` → `smush preview start APP_ID --profile watch --json`
→ `smush ui snapshot|tap|input|logs --session ID`. Every command, its expected output shape and the
recovery paths are in [docs/AGENT-WORKFLOW.md](docs/AGENT-WORKFLOW.md).

License: Apache-2.0.
