// contract violation: status outside 100-599 must be rejected.
(() => {
	async function handle(request, context) {
		return { status: 999, headers: {}, body: {} };
	}
	globalThis.__smushBackend = { handle };
})();
