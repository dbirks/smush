// notes backend: POST /notes stores the body via smush.db, GET /notes lists.
(() => {
	async function handle(request, context) {
		if (request.method === "POST" && request.path === "/notes") {
			const body = request.body && typeof request.body === "object" ? request.body : {};
			const id = body.id || "n" + Date.now();
			await smush.db.set("note:" + id, body);
			return { status: 201, headers: { "content-type": "application/json" }, body: { id } };
		}
		if (request.method === "GET" && request.path === "/notes") {
			const keys = await smush.db.list("note:", 100);
			const items = [];
			for (const k of keys) {
				const v = await smush.db.get(k);
				if (v !== null) items.push({ id: k.slice(5), note: v });
			}
			return { status: 200, headers: { "content-type": "application/json" }, body: { items } };
		}
		if (request.method === "DELETE" && request.path.startsWith("/notes/")) {
			const id = request.path.slice("/notes/".length);
			await smush.db.delete("note:" + id);
			return { status: 200, headers: { "content-type": "application/json" }, body: { deleted: id } };
		}
		return { status: 404, headers: {}, body: { error: "not found" } };
	}
	globalThis.__smushBackend = { handle };
})();
