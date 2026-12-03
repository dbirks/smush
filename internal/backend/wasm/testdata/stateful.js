// statefulness probe: a fresh guest per invocation means the counter can
// never see its own previous value.
(() => {
	async function handle(request, context) {
		globalThis.__n = (globalThis.__n || 0) + 1;
		return { status: 200, headers: {}, body: { n: globalThis.__n } };
	}
	globalThis.__smushBackend = { handle };
})();
