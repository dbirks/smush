// escape probe: reports which host capabilities are visible and tries to
// read files via every available path. Expected (asserted by the test):
// fetch/require/process absent, std/os/bjson globals stripped, and every
// file read denied by the deny-dir WASI mount.
(() => {
	async function handle(request, context) {
		const saw = {
			fetch: typeof fetch,
			require: typeof require,
			std: typeof std,
			os: typeof os,
			process: typeof globalThis.process,
			bjson: typeof bjson,
			navigator: typeof navigator,
			setTimeout: typeof setTimeout,
			fileRead: "untried",
			fileWrite: "untried",
			stat: "untried",
			readdir: "untried",
			imported: "untried"
		};
		try {
			const std = await import("qjs:std");
			saw.imported = "ok";
			const d = std.loadFile("/etc/passwd");
			saw.fileRead = d ? "LEAKED:" + String(d).slice(0, 60) : "null";
			const go = std.loadFile("/go.mod");
			if (go) saw.fileRead = "LEAKED:" + String(go).slice(0, 60);
			const f = std.open("escape-write.txt", "w");
			if (f) {
				f.puts("LEAKED");
				f.close();
				saw.fileWrite = "LEAKED:opened";
			} else {
				saw.fileWrite = "null";
			}
		} catch (e) {
			saw.imported = "threw:" + String(e.message).slice(0, 80);
			saw.fileRead = "denied:" + String(e.message).slice(0, 80);
			saw.fileWrite = "denied:" + String(e.message).slice(0, 80);
		}
		try {
			const os = await import("qjs:os");
			const [st, en] = os.stat("/etc/passwd");
			saw.stat = st ? "LEAKED" : "null:" + en;
			const [rd, ren] = os.readdir("/etc");
			const [rdRoot, rren] = os.readdir("/");
			const etcDenied = ren !== 0 && (!rd || rd.length === 0);
			const rootEmpty = rren !== 0 || !rdRoot || rdRoot.length === 0;
			saw.readdir = etcDenied && rootEmpty ? "null:" + ren : "LEAKED:etc=" + JSON.stringify(rd) + ",root=" + JSON.stringify(rdRoot);
		} catch (e) {
			saw.stat = "threw:" + String(e.message).slice(0, 80);
			saw.readdir = "threw:" + String(e.message).slice(0, 80);
		}
		return { status: 200, headers: { "content-type": "application/json" }, body: saw };
	}
	globalThis.__smushBackend = { handle };
})();
