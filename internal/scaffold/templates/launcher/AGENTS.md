# launcher
Only `apps.listInstalled` + `navigation.openApp` under the single `launcher` grant, with `launcher = true`.
Never claim it replaces or hides the native recovery menu — that always stays available to the user.
Show an EmptyState for an empty inventory and a code for a refused open; no other capabilities.
Check with `pnpm --filter @smush-examples/launcher typecheck && test`.
