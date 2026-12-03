// log backend: exercises smush.log and captures it via the driver ring.
(() => {
	async function handle(request, context) {
		smush.log("info", "hello from " + context.appID);
		return { status: 200, headers: {}, body: { ok: true } };
	}
	globalThis.__smushBackend = { handle };
})();
