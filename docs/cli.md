# CLI commands

Use `--json` for the `smush.cli/v1` result envelope and `--server` to select a server. A successful login saves the server URL separately from the token for subsequent commands.

- `smush build --project DIR` builds locally; `smush apps validate --project DIR` validates the project manifest.
- `smush deps install --project DIR --locked` installs from the frozen lockfile using the local pnpm cache.
- `smush deploy DIR` builds and uploads, registering a missing app; add `--device ID` to deploy it. `smush deploy APP_ID --generation N --device ID` deploys an existing generation. `smush deploy status APP_ID --device ID` lists deployment history. `--approve-migration` grants the storage-schema migration approval a deployment to a lower schema version needs (G-02); without it that deployment exits 6 with `error.details.reason=migration_approval_required` and the two schema versions, and nothing is deployed. Back up the server data before approving.
- `smush dev --project DIR` builds, uploads and starts a preview. `smush preview start APP_ID` accepts a registry UUID or manifest ID.
- `smush apps list|inspect APP_ID`, `smush devices list`, `smush devices revoke ID --confirm`, and `smush pair PHRASE` manage apps and devices. Device capabilities are unavailable until the server exposes an endpoint.
- `smush config schema APP_ID`, `smush config get APP_ID --device ID`, and `smush config set APP_ID --device ID --file values.json --dry-run` manage configuration. Omit `--dry-run` to save.
- `smush debug start --app ID --device ID --ttl 15m` opens a device debug session and prints its id; `smush debug list` shows every session (id, app, device, expiry, state); `smush debug command SESSION KIND [--args-json '{...}'] [--wait 30s] [--output shot.png]` queues one of `snapshot|tap|input|scroll|wait|screenshot|inspect|logs`, waits for the device result and prints the result JSON (`--json` wraps it in the usual envelope). For `screenshot`, `--output` writes the PNG (mode 0600) and text mode reports path, bytes and dimensions instead of the base64 blob. `smush debug stop SESSION` closes the session.
