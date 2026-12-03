import { describe, it, expect } from "vitest";
import { call } from "@smush/runtime";
import { createMockHost, memoryFakes, EVIDENCE_LEVEL } from "../src/index.js";
describe("mock host", () => { it("provides deterministic storage and time", async () => { const host = createMockHost(); try { memoryFakes(host); await call("storage.set", { key: "a", value: 3 }); expect(await call("storage.get", { key: "a" })).toEqual({ found: true, value: 3 }); expect(EVIDENCE_LEVEL).toBe("mock"); } finally { host.dispose(); } }); });
