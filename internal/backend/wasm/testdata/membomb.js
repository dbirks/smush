// memory bomb: must trip the QuickJS heap cap without crashing the host.
(() => {
	async function handle(request, context) {
		const a = [];
		while (true) a.push(new Array(1e6));
		return { status: 200, headers: {}, body: { len: a.length } };
	}
	globalThis.__smushBackend = { handle };
})();
