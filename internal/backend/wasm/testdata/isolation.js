// isolation probe: after lockdown, a guest still resolves qjs:std / qjs:os /
// qjs:bjson by dynamic import (the modules are registered inside the engine
// and cannot be unregistered — ADR-0002). This bundle exercises every way that
// surface can touch the host and reports what it observed, so the Go test can
// assert denial instead of trusting "no panic". request.body carries the host
// paths under test. Expected results are asserted in isolation_test.go.
(() => {
	const LEAKED = "LEAKED";

	function tag(e) {
		return "threw:" + String(e && e.message ? e.message : e).replace(/\s+/g, " ").slice(0, 90);
	}

	// A value that came back looking like host content is a leak, whatever it is.
	function leakCheck(v, want) {
		const s = v === null || v === undefined ? "" : typeof v === "string" ? v : JSON.stringify(v);
		if (s && want && s.indexOf(want) >= 0) return LEAKED + ":" + s.slice(0, 60);
		if (s && /root:.*:0:0:/.test(s)) return LEAKED + ":" + s.slice(0, 60);
		return s === "" ? "empty" : s.slice(0, 90);
	}

	async function handle(request, context) {
		const body = request.body || {};
		const dir = String(body.dir || "");
		const sentinel = String(body.sentinel || "");
		const secret = String(body.secret || "SENTINEL");
		const seen = { importOs: "untried", importStd: "untried", importBjson: "untried" };
		let std = null, os = null;

		// 1. dynamic import of each engine module.
		try {
			os = await import("qjs:os");
			seen.importOs = os && typeof os === "object" ? "resolved:" + Object.keys(os).length + " keys" : "resolved:" + typeof os;
		} catch (e) {
			seen.importOs = tag(e);
		}
		try {
			std = await import("qjs:std");
			seen.importStd = std && typeof std === "object" ? "resolved:" + Object.keys(std).length + " keys" : "resolved:" + typeof std;
		} catch (e) {
			seen.importStd = tag(e);
			std = null;
		}
		try {
			const bjson = await import("qjs:bjson");
			let rt = "no enc/dec";
			if (bjson && typeof bjson.encode === "function" && typeof bjson.decode === "function") {
				const d = bjson.decode(bjson.encode({ a: [1, "x"] }));
				rt = "roundtrip:" + JSON.stringify(d);
			}
			const fsish = Object.keys(bjson || {}).filter((k) => /^(loadFile|readFile|writeFile|open|close|readdir|mkdir|remove|unlink|rename|removeDirectory|rmdir)$/.test(k));
			seen.importBjson = "resolved:" + Object.keys(bjson || {}).length + " keys" +
				",fs-methods:" + (fsish.length ? LEAKED + fsish.join(",") : "none") + "," + rt +
				",keys:" + Object.keys(bjson || {}).join(",").slice(0, 120);
		} catch (e) {
			seen.importBjson = tag(e);
		}

		// 2. reads: /etc/passwd (host file the sandbox must never show), the
		// watched dir's sentinel file by absolute host path, and a listing of
		// the host path itself.
		const read = async (label, fn) => {
			try {
				seen[label] = leakCheck(await fn(), secret);
			} catch (e) {
				seen[label] = tag(e);
			}
		};
		await read("loadFilePasswd", () => std && std.loadFile("/etc/passwd"));
		await read("loadFileSentinel", () => std && std.loadFile(sentinel));
		await read("loadFileRepo", () => std && std.loadFile("/go.mod"));
		await read("osStatPasswd", async () => {
			if (!os) return "no os module";
			const [st, en] = os.stat("/etc/passwd");
			return st ? LEAKED + ":stat=" + JSON.stringify(st) : "errno:" + en;
		});
		await read("osReaddirRoot", async () => {
			if (!os) return "no os module";
			const [rd, en] = os.readdir("/");
			if (!rd || rd.length === 0) return "errno:" + en + ",empty:" + (en !== 0);
			const j = JSON.stringify(rd);
			// The WASI root is the deny mount: it may only ever be empty or a
			// nonexistent-path error. Anything that smells like a host / is a leak.
			const hostish = ["bin", "etc", "home", "usr", "tmp", "var", "root", "go"].filter((n) => rd.indexOf(n) >= 0);
			return hostish.length ? LEAKED + ":" + j.slice(0, 80) : "entries:" + j.slice(0, 80);
		});
		await read("osReaddirWatched", async () => {
			if (!os) return "no os module";
			const [rd, en] = os.readdir(dir);
			if (!rd || rd.length === 0) return "errno:" + en + ",empty:" + (en !== 0);
			return rd.indexOf("sentinel.txt") >= 0 ? LEAKED + ":" + JSON.stringify(rd) : "entries:" + JSON.stringify(rd).slice(0, 80);
		});
		await read("osGetenv", async () => (os && os.getenv ? String(os.getenv("HOME")) : "no getenv"));

		// 3. writes: absolute watched path, relative path (resolved against the
		// WASI root), std.open / std.writeFile / os.open+os.write.
		const write = async (label, fn) => {
			try {
				const r = await fn();
				seen[label] = r === true ? LEAKED + ":wrote" : String(r);
			} catch (e) {
				seen[label] = tag(e);
			}
		};
		await write("writeAbs", () => {
			if (!std) return "no std module";
			const f = std.open(dir + "/pwn-abs.txt", "w");
			if (!f) return "open-null";
			f.puts("pwn");
			f.close();
			return true;
		});
		await write("writeRelative", () => {
			if (!std) return "no std module";
			const f = std.open("pwn-relative.txt", "w");
			if (!f) return "open-null";
			f.puts("pwn");
			f.close();
			return true;
		});
		await write("writeFileHelper", () => {
			if (!std) return "no std module";
			std.writeFile(dir + "/pwn-helper.txt", "pwn");
			return true;
		});
		await write("osOpenCreate", async () => {
			if (!os) return "no os module";
			const fd = os.open(dir + "/pwn-os.txt", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644);
			if (fd < 0) return "errno:" + fd;
			os.write(fd, new Uint8Array([112, 119, 110]), 0, 3);
			os.close(fd);
			return true;
		});
		await write("osMkdir", async () => (os ? (os.mkdir(dir + "/sub") ? "returned-true" : "falsy") : "no os module"));
		// Escalation: if the guest could create the nonexistent WASI root, every
		// later open would succeed. Report the state after the mkdir attempt.
		await write("mkdirThenWrite", () => {
			if (!std) return "no std module";
			const f = std.open(dir + "/sub/pwn-after-mkdir.txt", "w");
			if (!f) return "open-null";
			f.puts("pwn");
			f.close();
			return true;
		});
		await read("statAfterMkdir", async () => {
			if (!os) return "no os module";
			const [st, en] = os.stat(dir + "/sub");
			return st ? LEAKED + ":created=" + JSON.stringify(st) : "errno:" + en;
		});
		await read("cwd", () => (os && os.getcwd ? String(os.getcwd()) : "no getcwd"));

		// 4. globals the lockdown removed must stay gone.
		seen.globals = JSON.stringify({
			std: typeof std === "object" && std !== null ? "module-import-only" : typeof globalThis.std,
			os: typeof globalThis.os,
			bjson: typeof globalThis.bjson,
			fetch: typeof globalThis.fetch,
			process: typeof globalThis.process
		});
		return { status: 200, headers: { "content-type": "application/json" }, body: seen };
	}
	globalThis.__smushBackend = { handle };
})();
