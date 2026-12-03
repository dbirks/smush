// contract violation: body above the response size limit.
(() => {
	async function handle(request, context) {
		const s = new Array(300).join("x");
		return { status: 200, headers: {}, body: { payload: s } };
	}
	globalThis.__smushBackend = { handle };
})();
