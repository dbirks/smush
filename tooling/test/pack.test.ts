import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterAll, describe, expect, it } from "vitest";
import { KIT_PACKAGE_NAMES, packKit, type KitManifest } from "../src/pack";

const tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

afterAll(() => {
  for (const dir of tempDirs) {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

interface FixtureSpec {
  dirName: string;
  name: string;
  license?: string;
  deps?: Record<string, string>;
  peerDeps?: Record<string, string>;
  publishConfig?: Record<string, unknown>;
  js: string;
  dts: string;
}

function createSyntheticWorkspace(): string {
  const root = makeTempDir("smush-pack-ws-");
  fs.writeFileSync(
    path.join(root, "package.json"),
    JSON.stringify({ name: "smush-monorepo", private: true, license: "Apache-2.0" }, null, 2),
  );
  fs.writeFileSync(path.join(root, "LICENSE"), "Apache License 2.0\n");

  fs.mkdirSync(path.join(root, "protocol", "capabilities"), { recursive: true });
  fs.writeFileSync(
    path.join(root, "protocol", "capabilities", "catalog.json"),
    JSON.stringify([{ id: "storage.get", version: 1 }], null, 2) + "\n",
  );
  fs.mkdirSync(path.join(root, "docs", "sdk"), { recursive: true });
  fs.writeFileSync(path.join(root, "docs", "sdk", "capabilities.md"), "# Capabilities\n");

  const specs: FixtureSpec[] = [
    {
      dirName: "protocol",
      name: "@smush/protocol",
      js: "export const PROTOCOL_VERSION = 1;\n",
      dts: "export declare const PROTOCOL_VERSION: 1;\n",
    },
    {
      dirName: "runtime",
      name: "@smush/runtime",
      license: "Apache-2.0",
      deps: { "@smush/protocol": "workspace:*" },
      js: 'import { PROTOCOL_VERSION } from "@smush/protocol";\nexport const runtimeVer = PROTOCOL_VERSION;\n',
      dts: "export declare const runtimeVer: 1;\n",
    },
    {
      dirName: "ui",
      name: "@smush/ui",
      license: "Apache-2.0",
      deps: { "@smush/runtime": "workspace:*" },
      js: 'import { runtimeVer } from "@smush/runtime";\nexport const uiVer = runtimeVer;\n',
      dts: "export declare const uiVer: 1;\n",
    },
    {
      dirName: "sdk",
      name: "@smush/sdk",
      license: "Apache-2.0",
      deps: { "@smush/protocol": "workspace:*", "@smush/runtime": "workspace:*" },
      js: 'import { PROTOCOL_VERSION } from "@smush/protocol";\nimport { runtimeVer } from "@smush/runtime";\nexport const sdkSum = PROTOCOL_VERSION + runtimeVer;\n',
      dts: "export declare const sdkSum: number;\n",
    },
    {
      dirName: "react",
      name: "@smush/react",
      license: "Apache-2.0",
      deps: { "@smush/runtime": "workspace:*", "@smush/ui": "workspace:*" },
      peerDeps: { react: "19.3.1" },
      js: 'import { uiVer } from "@smush/ui";\nexport const reactUi = uiVer;\n',
      dts: "export declare const reactUi: 1;\n",
    },
    {
      dirName: "server",
      name: "@smush/server",
      deps: { "@smush/protocol": "workspace:*" },
      js: 'import { PROTOCOL_VERSION } from "@smush/protocol";\nexport const serverVer = PROTOCOL_VERSION;\n',
      dts: "export declare const serverVer: 1;\n",
    },
    {
      dirName: "testing",
      name: "@smush/testing",
      deps: { "@smush/protocol": "workspace:*", "@smush/runtime": "workspace:*" },
      js: 'import { runtimeVer } from "@smush/runtime";\nexport const testingVer = runtimeVer;\n',
      dts: "export declare const testingVer: 1;\n",
    },
    // Non-kit packages that MUST NOT be included in the kit:
    {
      dirName: "preview",
      name: "@smush/preview",
      js: "export const preview = true;\n",
      dts: "export declare const preview: boolean;\n",
    },
    {
      dirName: "client",
      name: "@smush/client",
      js: "export const client = true;\n",
      dts: "export declare const client: boolean;\n",
    },
  ];

  for (const spec of specs) {
    const pkgDir = path.join(root, "packages", spec.dirName);
    fs.mkdirSync(path.join(pkgDir, "src"), { recursive: true });
    fs.writeFileSync(path.join(pkgDir, "src", "index.js"), spec.js);
    fs.writeFileSync(path.join(pkgDir, "src", "index.d.ts"), spec.dts);
    const manifest: Record<string, unknown> = {
      name: spec.name,
      version: "0.1.0",
      private: true,
      type: "module",
      ...(spec.license ? { license: spec.license } : {}),
      exports: {
        ".": {
          types: "./dist/index.d.ts",
          import: "./dist/index.js",
        },
      },
      scripts: {
        build: 'node -e "const fs=require(\'fs\');fs.mkdirSync(\'dist\',{recursive:true});fs.copyFileSync(\'src/index.js\',\'dist/index.js\');fs.copyFileSync(\'src/index.d.ts\',\'dist/index.d.ts\');"',
      },
    };
    if (spec.deps) manifest.dependencies = spec.deps;
    if (spec.peerDeps) manifest.peerDependencies = spec.peerDeps;
    if (spec.publishConfig) manifest.publishConfig = spec.publishConfig;
    fs.writeFileSync(path.join(pkgDir, "package.json"), JSON.stringify(manifest, null, 2) + "\n");
  }

  return root;
}

function readTarMember(tgzPath: string, memberPath: string): string {
  return execFileSync("tar", ["-xOzf", tgzPath, memberPath], { encoding: "utf8" });
}

function listTarMembers(tgzPath: string): string[] {
  return execFileSync("tar", ["-tzf", tgzPath], { encoding: "utf8" })
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
}

describe("sdk:pack", () => {
  it("packs kit packages deterministically with kit.json, catalog, docs, and no registry/publishConfig", async () => {
    const ws = createSyntheticWorkspace();
    const out1 = path.join(makeTempDir("smush-kit-1-"), "kit");
    const out2 = path.join(makeTempDir("smush-kit-2-"), "kit");

    const kit1: KitManifest = await packKit({ root: ws, outputDir: out1 });
    const kit2: KitManifest = await packKit({ root: ws, outputDir: out2, skipBuild: true });
    expect(kit2).toEqual(kit1);

    expect(kit1.kitVersion).toBe("0.1.0");
    expect(kit1.capabilitiesCatalog).toBe("catalog.json");
    expect(kit1.reactVersion).toBe("19.3.1");
    expect(kit1.packages.map((p) => p.name)).toEqual(KIT_PACKAGE_NAMES.map((n) => `@smush/${n}`));
    expect(kit1.packages.some((p) => p.name === "@smush/preview" || p.name === "@smush/client")).toBe(false);

    expect(fs.existsSync(path.join(out1, "catalog.json"))).toBe(true);
    expect(fs.existsSync(path.join(out1, "docs", "capabilities.md"))).toBe(true);
    expect(fs.readFileSync(path.join(out1, "kit.json"), "utf8")).toBe(
      fs.readFileSync(path.join(out2, "kit.json"), "utf8"),
    );

    for (const entry of kit1.packages) {
      const tgz1 = path.join(out1, entry.file);
      const tgz2 = path.join(out2, entry.file);
      expect(fs.existsSync(tgz1)).toBe(true);

      const bytes1 = fs.readFileSync(tgz1);
      const bytes2 = fs.readFileSync(tgz2);
      expect(bytes1.equals(bytes2)).toBe(true);

      const expectedIntegrity = `sha512-${createHash("sha512").update(bytes1).digest("base64")}`;
      expect(entry.integrity).toBe(expectedIntegrity);
      expect(entry.license).toBe("Apache-2.0");

      const members = listTarMembers(tgz1);
      expect(members).toContain("package/dist/index.js");
      expect(members).toContain("package/dist/index.d.ts");
      expect(members).toContain("package/package.json");

      const rawPkg = readTarMember(tgz1, "package/package.json");
      expect(rawPkg).not.toContain("workspace:");
      expect(rawPkg).not.toContain("publishConfig");
      expect(rawPkg).not.toMatch(/https?:\/\/[^\s"']*registry/iu);

      const parsedPkg = JSON.parse(rawPkg) as {
        private?: boolean;
        publishConfig?: unknown;
        dependencies?: Record<string, string>;
      };
      expect(parsedPkg.private).toBe(true);
      expect(parsedPkg.publishConfig).toBeUndefined();
      for (const [depName, depSpec] of Object.entries(parsedPkg.dependencies ?? {})) {
        if (depName.startsWith("@smush/")) {
          expect(depSpec.startsWith("file:./vendor/smush-sdk/")).toBe(true);
        }
      }
    }
  });

  it("installs offline via pnpm into a project directory containing spaces", async () => {
    const ws = createSyntheticWorkspace();
    const kitDir = path.join(makeTempDir("smush-kit-install-"), "kit");
    const kit = await packKit({ root: ws, outputDir: kitDir });

    const sandboxHome = makeTempDir("smush-home-");
    const projDir = path.join(makeTempDir("smush-proj-"), "dir with spaces", "app");
    const vendorDir = path.join(projDir, "vendor", "smush-sdk");
    fs.mkdirSync(vendorDir, { recursive: true });
    for (const pkg of kit.packages) {
      fs.copyFileSync(path.join(kitDir, pkg.file), path.join(vendorDir, pkg.file));
    }

    fs.writeFileSync(
      path.join(projDir, "package.json"),
      JSON.stringify(
        {
          name: "standalone-test-app",
          version: "0.1.0",
          private: true,
          type: "module",
          dependencies: {
            "@smush/sdk": "file:./vendor/smush-sdk/sdk-0.1.0.tgz",
            "@smush/ui": "file:./vendor/smush-sdk/ui-0.1.0.tgz",
          },
        },
        null,
        2,
      ) + "\n",
    );

    execFileSync("pnpm", ["install", "--offline"], {
      cwd: projDir,
      env: {
        PATH: process.env.PATH,
        HOME: sandboxHome,
      },
      stdio: "pipe",
    });

    const lockfile = fs.readFileSync(path.join(projDir, "pnpm-lock.yaml"), "utf8");
    expect(lockfile).toContain("tarball: file:vendor/smush-sdk/protocol-0.1.0.tgz");
    expect(lockfile).toContain("tarball: file:vendor/smush-sdk/runtime-0.1.0.tgz");
    expect(lockfile).toContain("tarball: file:vendor/smush-sdk/sdk-0.1.0.tgz");
    expect(lockfile).toContain("tarball: file:vendor/smush-sdk/ui-0.1.0.tgz");

    const out = execFileSync(
      "node",
      ["--input-type=module", "-e", 'import { sdkSum } from "@smush/sdk"; import { uiVer } from "@smush/ui"; console.log(JSON.stringify({ sdkSum, uiVer }));'],
      { cwd: projDir, encoding: "utf8" },
    );
    expect(JSON.parse(out.trim())).toEqual({ sdkSum: 2, uiVer: 1 });
  });

  it("rejects unmapped workspace:* dependencies", async () => {
    const ws = createSyntheticWorkspace();
    const sdkPkgPath = path.join(ws, "packages", "sdk", "package.json");
    const sdkPkg = JSON.parse(fs.readFileSync(sdkPkgPath, "utf8")) as {
      dependencies: Record<string, string>;
    };
    sdkPkg.dependencies["@smush/preview"] = "workspace:*";
    fs.writeFileSync(sdkPkgPath, JSON.stringify(sdkPkg, null, 2) + "\n");

    const outDir = path.join(makeTempDir("smush-kit-bad-"), "kit");
    await expect(packKit({ root: ws, outputDir: outDir })).rejects.toThrow(/not in the SDK kit/u);
  });
});
