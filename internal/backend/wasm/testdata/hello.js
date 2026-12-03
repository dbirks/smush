// hello backend (IIFE shape the build package produces for a handler module).
(() => {
	async function handle(request, context) {
		return {
			status: 200,
			headers: {
				"content-type": "application/json",
				"x-smush-hello": "yes",
				"content-encoding": "must-be-dropped",
				"Set-Cookie": "also-dropped=1"
			},
			body: { hello: request.path, app: context.appID, gen: context.generation }
		};
	}
	globalThis.__smushBackend = { handle };
})();
