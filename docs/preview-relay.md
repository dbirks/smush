# Preview relay integration

The admin console should fetch the preview session, load its app generation into the isolated preview iframe, and keep a cancellable long-poll loop on `GET /api/v1/preview/sessions/{id}/next?wait=25`. A 204 means repeat the poll. For a command response, call the preview controller's `sendDebug(command, args)` and POST `{commandId, ok: true, result}` to `/api/v1/preview/sessions/{id}/results`; on failure post `{commandId, ok: false, error: {code, message, retryable}}`. Include the normal session cookie and CSRF header on POST. Stop polling on page disposal, session closure, or expiry. Use the preview controller's existing source and origin checks; do not expose the admin API to the iframe.

`reset` and `simulate` use controller methods rather than `sendDebug`; they do not currently provide an acknowledgement from the frame. Screenshot requests are reserved for a separate driver poll and must not be sent to the frame.

The server now exposes `driver-token`, loopback-only `driver/redeem`, and a separate
`driver-next` screenshot queue. Driver tokens are held as hashes in memory and expire
after five minutes or server restart. App-scoped bearer tokens cannot mint driver
sessions because the session schema cannot preserve their app restrictions. The CLI launches the local Playwright driver using Node and a repository found via
`SMUSH_REPO` or a parent directory. Install Playwright and its Chromium browser in
the repository before starting headless preview. The console fetches the authorized
generation bundle through the preview session and forwards it to the isolated iframe.
