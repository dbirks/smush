import { readFileSync, readdirSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { repoPath } from "./helper.ts";

const pkgDir = repoPath("packages", "sdk");

describe("package constraints (AC-26, SDK-01)", () => {
  it("declares only protocol and runtime as dependencies", () => {
    const pkg = JSON.parse(readFileSync(pkgDir + "/package.json", "utf8")) as {
      name: string; version: string; private: boolean; type: string; exports: Record<string, Record<string, string>>;
      dependencies: Record<string, string>; scripts: Record<string, string>;
    };
    expect(pkg.name).toBe("@smush/sdk");
    expect(pkg.version).toBe("0.1.0");
    expect(pkg.private).toBe(true);
    expect(pkg.type).toBe("module");
    expect(Object.keys(pkg.dependencies).sort()).toEqual(["@smush/protocol", "@smush/runtime"]);
    expect(pkg.dependencies["@smush/protocol"]).toBe("workspace:*");
    expect(pkg.dependencies["@smush/runtime"]).toBe("workspace:*");
    expect(pkg.exports["."]?.types).toBe("./dist/index.d.ts");
    expect(pkg.exports["."]?.import).toBe("./dist/index.js");
    expect(pkg.scripts.build).toBe("tsc -p tsconfig.build.json");
    expect(pkg.scripts.test).toBe("vitest run");
  });

  it("has no UI-framework dependency or UI-package edge anywhere in src (AC-26)", () => {
    const files = readdirSync(pkgDir + "/src/namespaces").filter((f) => f.endsWith(".ts")).map((f) => `src/namespaces/${f}`);
    files.push("src/index.ts", "src/invoke.ts", "src/args.ts", "src/facades.ts");
    for (const file of files) {
      const text = readFileSync(pkgDir + "/" + file, "utf8");
      // grep -r "react" src must be empty, in any casing
      expect(text.toLowerCase(), `${file} mentions react`).not.toContain("react");
      const code = text.split("\n").filter((line) => !/^\s*(\*|\/\*|\/\/)/.test(line)).join("\n");
      const specs = [...code.matchAll(/\bfrom\s*"([^"]+)"|\bimport\s*\(\s*"([^"]+)"/g)].map((m) => m[1] ?? m[2]!);
      for (const spec of specs) {
        expect(spec, `${file} imports ${spec}`).not.toBe("@smush/ui");
        expect(spec, `${file} imports ${spec}`).not.toMatch(/react/i);
      }
      expect(code, `${file} uses a DOM global`).not.toMatch(/\b(document|window|HTMLElement|localStorage)\b/);
      // no Node built-ins: the SDK bundle must run inside QuickJS
      expect(specs, `${file} imports a node builtin`).toEqual(specs.filter((s) => !s.startsWith("node:")));
    }
  });

  it("builds ES2022-only output with declarations", () => {
    const build = JSON.parse(readFileSync(pkgDir + "/tsconfig.build.json", "utf8")) as { compilerOptions: Record<string, unknown> };
    expect(build.compilerOptions.rootDir).toBe("src");
    expect(build.compilerOptions.outDir).toBe("dist");
    const base = JSON.parse(readFileSync(repoPath("tsconfig.base.json"), "utf8")) as { compilerOptions: { lib: string[] } };
    expect(base.compilerOptions.lib).toEqual(["ES2022"]);
  });
});
