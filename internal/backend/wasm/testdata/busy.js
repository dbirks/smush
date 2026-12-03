// busy backend: burns guest wall time (ms from request.body.ms) so
// concurrency-limit tests can saturate the driver.
(() => {
	async function handle(request, context) {
		const ms = request.body && request.body.ms ? request.body.ms : 200;
		const end = Date.now() + ms;
		while (Date.now() < end) { /* busy wait */ }
		return { status: 200, headers: {}, body: { done: true } };
	}
	globalThis.__smushBackend = { handle };
})();
