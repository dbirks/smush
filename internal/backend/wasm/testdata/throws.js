// handler that throws: must surface as INTERNAL with the JS message only.
(() => {
	async function handle(request, context) {
		throw new Error("boom from handler");
	}
	globalThis.__smushBackend = { handle };
})();
