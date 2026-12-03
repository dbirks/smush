// infinite loop: must be terminated by the wall-time budget.
(() => {
	async function handle(request, context) {
		while (true) { /* spin */ }
		return { status: 200, headers: {}, body: {} };
	}
	globalThis.__smushBackend = { handle };
})();
