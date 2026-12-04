import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import { createMockHost, dbFakes } from "../src/index.js";
import type { Fake } from "../src/index.js";

/**
 * RR10-004: the `db.query` pagination contract of the `@smush/testing` fakes is the one the
 * native hosts implement, and it must be byte-for-byte interchangeable with the preview fake
 * (packages/preview/src/providers/db.ts + the matching case in packages/preview/test/db.test.ts
 * assert the same default and the same cursor vectors).
 *
 * Canonical behaviour, from the hosts:
 *  - omitted `limit` → the registry maximum 500 (`db.query.limits.maxLimit`): Android
 *    `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:164-173`, Apple
 *    `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1092-1104`.
 *  - `nextCursor` is the plain decimal offset of the next page, no leading zeros, ≤18 digits,
 *    present only when `truncated`: Android
 *    `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:309` with the
 *    `CURSOR` regex at `:734`, Apple
 *    `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:323` decoded by
 *    `CapabilityBroker.swift:1307-1318`.
 */

const DEFAULT_CANONICAL_LIMIT = 500;

/** Shared vectors: which cursors the canonical format admits. */
const CURSOR_VECTORS: Array<[string, "accept" | "reject"]> = [
  ["0", "accept"],
  ["2", "accept"],
  ["500", "accept"],
  ["999999999999999999", "accept"], // 18 digits: a huge offset past every end is an empty page
  ["c2", "reject"], // the preview/host format is decimal; the old `c`-prefixed format is gone
  ["01", "reject"],
  ["-1", "reject"],
  ["", "reject"],
  ["abc", "reject"],
  ["1234567890123456789", "reject"], // 19 digits, rejected by Android's CURSOR regex
];

type Page = { records: Array<Record<string, unknown>>; truncated: boolean; nextCursor?: string };

async function withDb(body: () => Promise<void>): Promise<void> {
  const host = createMockHost({ now: 0 });
  const { fakes }: { fakes: Record<string, Fake> } = dbFakes();
  for (const [method, fn] of Object.entries(fakes)) host.fake(method, fn);
  try {
    await call("db.createCollection", {
      name: "entries",
      fields: {
        id: { type: "string", required: true },
        body: { type: "string", required: true },
      },
      primaryKey: "id",
    });
    await body();
  } finally {
    host.dispose();
  }
}

async function seed(count: number): Promise<void> {
  for (let i = 0; i < count; i += 1) {
    await call("db.insert", { collection: "entries", record: { id: `p${String(i).padStart(4, "0")}`, body: `row ${i}` } });
  }
}

describe("db.query pagination matches the native hosts (RR10-004)", () => {
  it("defaults an omitted limit to the canonical 500-row page and continues with a decimal cursor", async () => {
    await withDb(async () => {
      await seed(DEFAULT_CANONICAL_LIMIT + 1);

      const page1 = await call<Page>("db.query", { collection: "entries" });
      expect(page1.records).toHaveLength(DEFAULT_CANONICAL_LIMIT);
      expect(page1.truncated).toBe(true);
      expect(page1.nextCursor).toBe(String(DEFAULT_CANONICAL_LIMIT)); // decimal offset, not `c500`
      // Asking for the registry maximum explicitly is the same page.
      expect(await call<Page>("db.query", { collection: "entries", limit: DEFAULT_CANONICAL_LIMIT })).toEqual(page1);

      const page2 = await call<Page>("db.query", { collection: "entries", cursor: page1.nextCursor });
      expect(page2.records.map((row) => row.id)).toEqual(["p0500"]);
      expect(page2.truncated).toBe(false);
      expect("nextCursor" in page2).toBe(false);

      // Small pages keep the same contract: the cursor of page 1 fetches page 2 exactly.
      const small1 = await call<Page>("db.query", { collection: "entries", limit: 2 });
      expect(small1.records.map((row) => row.id)).toEqual(["p0000", "p0001"]);
      expect(small1.nextCursor).toBe("2");
      const small2 = await call<Page>("db.query", { collection: "entries", limit: 2, cursor: "2" });
      expect(small2.records.map((row) => row.id)).toEqual(["p0002", "p0003"]);
    });
  });

  it("accepts and rejects the same cursors as the canonical host format", async () => {
    await withDb(async () => {
      await seed(3);
      for (const [cursor, verdict] of CURSOR_VECTORS) {
        if (verdict === "accept") {
          await expect(call<Page>("db.query", { collection: "entries", cursor })).resolves.toMatchObject({
            truncated: false,
          });
        } else {
          await expect(call("db.query", { collection: "entries", cursor })).rejects.toMatchObject({
            code: "INVALID_ARGUMENT",
          });
        }
      }
      // Out-of-range and non-integer limits follow the same rule as the hosts: 1..maxLimit,
      // and an omitted limit means the maximum rather than a smaller private default.
      for (const limit of [0, -1, 1.5, "2", null, true, DEFAULT_CANONICAL_LIMIT + 1, 900]) {
        await expect(call("db.query", { collection: "entries", limit })).rejects.toMatchObject({
          code: "INVALID_ARGUMENT",
        });
      }
      await expect(call<Page>("db.query", { collection: "entries", limit: DEFAULT_CANONICAL_LIMIT })).resolves.toMatchObject({
        truncated: false,
      });
    });
  });
});
