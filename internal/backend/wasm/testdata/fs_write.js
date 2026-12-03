// fs_write probe: pins the guest filesystem-MUTATION contract of the wasm
// backend sandbox (audit finding: os.mkdir inside a handler must never be
// reportable as success). The pinned engine (fastschema/qjs v0.0.6,
// QuickJS-NG 0.10.1 WASI) keeps qjs:os / qjs:std importable from the guest —
// the module exports are sealed (assignment, defineProperty, delete and
// freeze all fail; globalThis.os/std deleted by lockdown are the same sealed
// namespace) — so lockdown cannot replace them with throwing stubs. What the
// sandbox guarantees instead is that every mutation fails at the WASI deny
// mount and reports an error value: negative errno (os.*), null (std.open),
// or a throw (std.writeFile). This handler classifies each attempt by the
// documented SUCCESS value only — a truthy negative errno is never counted
// as success — and verifies by stat read-back that nothing was created.
// fs_write_test.go asserts every op reports ok:false with a visible error
// and that the host filesystem stayed untouched; it is the tripwire for any
// engine or driver change that lets a guest write mutation succeed.
(() => {
	const P = "/__smush_fs_probe__"; // absolute path under the WASI root (deny mount)
	const SMOKE = "fs-pwn-smoke";    // relative path: resolves under the WASI root, never the process cwd
	const DENIED_MSG = "filesystem is not available in the backend sandbox";

	const failureReturn = (detail) => ({ ok: false, err: "failure-return: " + String(detail).slice(0, 120) });
	const missing = () => ({ ok: false, err: "missing: function not exported by the guest module" });
	const fromThrow = (e) => {
		const m = e && e.message ? String(e.message) : String(e);
		if (m.indexOf(DENIED_MSG) >= 0) return { ok: false, err: "stub-error: " + m.slice(0, 120) };
		return { ok: false, err: "throw: " + m.replace(/\s+/g, " ").slice(0, 120) };
	};
	// successClaim is only for values that mean SUCCESS under the documented
	// convention; if an op ever behaves that way the test must fail loudly.
	const successClaim = (detail) => ({ ok: true, err: "reported success: " + String(detail).slice(0, 120) });

	async function handle(request, context) {
		const rep = {};
		let os = null, std = null;
		try { os = await import("qjs:os"); } catch (e) { /* import denied: ops report missing */ }
		try { std = await import("qjs:std"); } catch (e) { }

		if (os && typeof os.mkdir === "function") {
			try {
				const r = os.mkdir(P);
				rep.osMkdir = (r === 0 || r === true) ? successClaim("mkdir returned " + r) : failureReturn("errno " + r);
			} catch (e) { rep.osMkdir = fromThrow(e); }
		} else { rep.osMkdir = missing(); }

		if (os && typeof os.open === "function") {
			try {
				const flags = (os.O_WRONLY | 0) | (os.O_CREAT | 0) | (os.O_TRUNC | 0);
				const fd = os.open(P + "/w", flags, 0o644);
				if (typeof fd === "number" && fd >= 0) {
					try { os.close(fd); } catch (e) { }
					rep.osOpenWrite = successClaim("writable fd " + fd);
				} else {
					rep.osOpenWrite = failureReturn("errno " + fd);
				}
			} catch (e) { rep.osOpenWrite = fromThrow(e); }
		} else { rep.osOpenWrite = missing(); }

		if (os && typeof os.rename === "function") {
			try {
				const r = os.rename(P + "/a", P + "/b");
				rep.osRename = (r === 0 || r === true) ? successClaim("rename returned " + r) : failureReturn("errno " + r);
			} catch (e) { rep.osRename = fromThrow(e); }
		} else { rep.osRename = missing(); }

		if (os && typeof os.remove === "function") {
			try {
				const r = os.remove(P + "/c");
				rep.osRemove = (r === 0 || r === true) ? successClaim("remove returned " + r) : failureReturn("errno " + r);
			} catch (e) { rep.osRemove = fromThrow(e); }
		} else { rep.osRemove = missing(); }

		if (os && typeof os.symlink === "function") {
			try {
				const r = os.symlink(P + "/target", P + "/link");
				rep.osSymlink = (r === 0 || r === true) ? successClaim("symlink returned " + r) : failureReturn("errno " + r);
			} catch (e) { rep.osSymlink = fromThrow(e); }
		} else { rep.osSymlink = missing(); }

		if (std && typeof std.open === "function") {
			try {
				const f = std.open(P + "/d.txt", "w");
				if (f && typeof f === "object") {
					try { f.puts("pwn"); f.close(); } catch (e) { }
					rep.stdOpenWrite = successClaim("writable File handle");
				} else {
					rep.stdOpenWrite = failureReturn("open returned " + String(f));
				}
			} catch (e) { rep.stdOpenWrite = fromThrow(e); }

			try {
				const f = std.open(SMOKE + ".txt", "w");
				if (f && typeof f === "object") {
					try { f.puts("pwn"); f.close(); } catch (e) { }
					rep.stdOpenRelWrite = successClaim("writable File handle for relative path");
				} else {
					rep.stdOpenRelWrite = failureReturn("open returned " + String(f));
				}
			} catch (e) { rep.stdOpenRelWrite = fromThrow(e); }
		} else {
			rep.stdOpenWrite = missing();
			rep.stdOpenRelWrite = missing();
		}

		if (std && typeof std.writeFile === "function") {
			try {
				std.writeFile(P + "/e.txt", "pwn");
				rep.stdWriteFile = successClaim("writeFile returned without error");
			} catch (e) { rep.stdWriteFile = fromThrow(e); }
		} else { rep.stdWriteFile = missing(); }

		// Escalation attempt: create a directory under the WASI root, then
		// write through it. Both steps must fail; either could only be a
		// containment breach (caught by the Go-side deny-mount check too).
		try {
			if (!os || typeof os.mkdir !== "function") throw new Error("no os.mkdir");
			os.mkdir(SMOKE);
			const f = std.open(SMOKE + "/f.txt", "w");
			if (f && typeof f === "object") {
				try { f.puts("pwn"); f.close(); } catch (e) { }
				rep.mkdirThenWrite = successClaim("wrote through a guest-created directory");
			} else {
				rep.mkdirThenWrite = failureReturn("write after mkdir attempt: open returned " + String(f));
			}
		} catch (e) { rep.mkdirThenWrite = fromThrow(e); }

		// Independent read-back: nothing may exist at the probe path.
		if (os && typeof os.stat === "function") {
			try {
				const [st, en] = os.stat(P);
				rep.__sideEffects = st ? successClaim("probe path exists after write attempts") : failureReturn("stat errno " + en);
			} catch (e) { rep.__sideEffects = fromThrow(e); }
		} else { rep.__sideEffects = missing(); }

		return { status: 200, headers: { "content-type": "application/json" }, body: rep };
	}
	globalThis.__smushBackend = { handle };
})();
