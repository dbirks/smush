// pnpm sdk:pack -- --output DIR
// Build all @smush/* SDK kit packages, pack deterministic tarballs with
// internal workspace:* dependencies rewritten to local file: specs, and emit
// kit.json + catalog.json + docs/.

import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const KIT_PACKAGE_NAMES = [
  "protocol",
  "runtime",
  "ui",
  "sdk",
  "react",
  "server",
  "testing",
] as const;

export interface KitPackageEntry {
  name: string;
  version: string;
  file: string;
  integrity: string;
  license: string;
  exports: Record<string, unknown>;
}

export interface KitManifest {
  kitVersion: string;
  packages: KitPackageEntry[];
  capabilitiesCatalog: string;
  reactVersion: string;
}

export interface PackOptions {
  root?: string;
  outputDir: string;
  skipBuild?: boolean;
}

interface PackageManifest {
  name?: string;
  version?: string;
  private?: boolean;
  type?: string;
  description?: string;
  license?: string;
  exports?: Record<string, unknown>;
  main?: string;
  types?: string;
  bin?: unknown;
  sideEffects?: unknown;
  files?: string[];
  scripts?: Record<string, string>;
  dependencies?: Record<string, string>;
  peerDependencies?: Record<string, string>;
  optionalDependencies?: Record<string, string>;
  devDependencies?: Record<string, string>;
  publishConfig?: unknown;
  [key: string]: unknown;
}

interface ResolvedKitPackage {
  dirName: string;
  pkgDir: string;
  name: string;
  shortName: string;
  version: string;
  file: string;
  manifest: PackageManifest;
}

const DEFAULT_REACT_VERSION = "19.3.1";
const DEP_SECTIONS = ["dependencies", "peerDependencies", "optionalDependencies"] as const;

/** Default repo root: two levels up from tooling/src. */
export function defaultRepoRoot(): string {
  return path.resolve(fileURLToPath(new URL(".", import.meta.url)), "..", "..");
}

function readJsonFile<T>(filePath: string): T {
  const raw = fs.readFileSync(filePath, "utf8");
  return JSON.parse(raw) as T;
}

function copyDirRecursive(srcDir: string, dstDir: string): void {
  fs.mkdirSync(dstDir, { recursive: true });
  const entries = fs.readdirSync(srcDir, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name));
  for (const entry of entries) {
    const srcPath = path.join(srcDir, entry.name);
    const dstPath = path.join(dstDir, entry.name);
    if (entry.isDirectory()) {
      copyDirRecursive(srcPath, dstPath);
    } else if (entry.isFile()) {
      fs.copyFileSync(srcPath, dstPath);
    } else if (entry.isSymbolicLink()) {
      const target = fs.realpathSync(srcPath);
      const stat = fs.statSync(target);
      if (stat.isDirectory()) {
        copyDirRecursive(target, dstPath);
      } else {
        fs.copyFileSync(target, dstPath);
      }
    }
  }
}

function runPnpm(args: string[], cwd: string): string {
  try {
    return execFileSync("pnpm", args, {
      cwd,
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch (err) {
    const execErr = err as { status?: number; stdout?: string; stderr?: string; message?: string };
    const detail = [execErr.stdout, execErr.stderr].filter((s) => s && s.trim().length > 0).join("\n").trim();
    throw new Error(
      `pnpm ${args.join(" ")} failed in ${cwd}${execErr.status !== undefined ? ` (exit ${execErr.status})` : ""}${detail ? `:\n${detail}` : ""}`,
    );
  }
}

function hasRegistryUrl(value: unknown): string | undefined {
  if (typeof value === "string") {
    if (/https?:\/\/[^\s"']*registry|https?:\/\/registry\./iu.test(value)) {
      return value;
    }
    return undefined;
  }
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = hasRegistryUrl(item);
      if (found !== undefined) return found;
    }
    return undefined;
  }
  if (value !== null && typeof value === "object") {
    for (const [k, v] of Object.entries(value)) {
      if (k === "publishConfig") return k;
      const found = hasRegistryUrl(v);
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

function rewriteManifestForKit(
  manifest: PackageManifest,
  pkgMap: ReadonlyMap<string, ResolvedKitPackage>,
): PackageManifest {
  const out: PackageManifest = {};
  for (const [key, value] of Object.entries(manifest)) {
    if (key === "publishConfig" || key === "devDependencies" || key === "scripts") {
      continue;
    }
    if (key === "dependencies" || key === "peerDependencies" || key === "optionalDependencies") {
      const deps = value as Record<string, string> | undefined;
      if (deps && typeof deps === "object") {
        const rewritten: Record<string, string> = {};
        for (const [depName, depSpec] of Object.entries(deps)) {
          const kitPkg = pkgMap.get(depName);
          if (kitPkg !== undefined) {
            // pnpm resolves file: specs inside a tarball relative to the installing
            // project root, where smush sdk install places tarballs in vendor/smush-sdk/.
            rewritten[depName] = `file:./vendor/smush-sdk/${kitPkg.file}`;
          } else if (depSpec.startsWith("workspace:")) {
            throw new Error(`package ${manifest.name ?? "?"} depends on ${depName} (${depSpec}) which is not in the SDK kit`);
          } else {
            rewritten[depName] = depSpec;
          }
        }
        out[key] = rewritten;
      }
      continue;
    }
    out[key] = value;
  }
  out.private = true;
  for (const section of DEP_SECTIONS) {
    const deps = out[section];
    if (deps) {
      for (const [depName, depSpec] of Object.entries(deps)) {
        if (depSpec.startsWith("workspace:")) {
          throw new Error(`unrewritten workspace dependency ${depName}: ${depSpec}`);
        }
      }
    }
  }
  const bad = hasRegistryUrl(out);
  if (bad !== undefined) {
    throw new Error(`package ${manifest.name ?? "?"} manifest contains prohibited registry/publish setting (${bad})`);
  }
  return out;
}

function resolveKitPackages(root: string): ResolvedKitPackage[] {
  const resolved: ResolvedKitPackage[] = [];
  for (const dirName of KIT_PACKAGE_NAMES) {
    const pkgDir = path.join(root, "packages", dirName);
    const pkgJsonPath = path.join(pkgDir, "package.json");
    if (!fs.existsSync(pkgJsonPath)) {
      continue;
    }
    const manifest = readJsonFile<PackageManifest>(pkgJsonPath);
    const name = manifest.name;
    const version = manifest.version;
    if (!name || !name.startsWith("@smush/")) {
      throw new Error(`${pkgJsonPath}: expected @smush/* package name, got ${String(name)}`);
    }
    if (!version || typeof version !== "string") {
      throw new Error(`${pkgJsonPath}: missing version`);
    }
    const shortName = name.slice("@smush/".length);
    if (!shortName || shortName.includes("/")) {
      throw new Error(`${pkgJsonPath}: invalid scoped name ${name}`);
    }
    resolved.push({
      dirName,
      pkgDir,
      name,
      shortName,
      version,
      file: `${shortName}-${version}.tgz`,
      manifest,
    });
  }
  if (resolved.length === 0) {
    throw new Error(`no @smush/* kit packages found under ${path.join(root, "packages")}`);
  }
  return resolved;
}

function resolveReactVersion(root: string, packages: readonly ResolvedKitPackage[]): string {
  const reactPkg = packages.find((p) => p.name === "@smush/react");
  if (reactPkg) {
    const peer = reactPkg.manifest.peerDependencies?.react;
    if (peer) return peer;
    const dev = reactPkg.manifest.devDependencies?.react;
    if (dev) return dev;
  }
  const reactJsonPath = path.join(root, "packages", "react", "package.json");
  if (fs.existsSync(reactJsonPath)) {
    const m = readJsonFile<PackageManifest>(reactJsonPath);
    const peer = m.peerDependencies?.react ?? m.devDependencies?.react;
    if (peer) return peer;
  }
  return DEFAULT_REACT_VERSION;
}

export async function packKit(options: PackOptions): Promise<KitManifest> {
  const root = path.resolve(options.root ?? defaultRepoRoot());
  const outDir = path.resolve(options.outputDir);

  const rootPkgPath = path.join(root, "package.json");
  const rootLicense = fs.existsSync(rootPkgPath)
    ? (readJsonFile<PackageManifest>(rootPkgPath).license ?? "Apache-2.0")
    : "Apache-2.0";

  const catalogSrc = path.join(root, "protocol", "capabilities", "catalog.json");
  if (!fs.existsSync(catalogSrc)) {
    throw new Error(`missing capability catalog at ${catalogSrc}`);
  }

  const packages = resolveKitPackages(root);
  const pkgMap = new Map<string, ResolvedKitPackage>(packages.map((p) => [p.name, p]));

  if (!options.skipBuild) {
    for (const pkg of packages) {
      if (pkg.manifest.scripts?.build) {
        runPnpm(["--dir", pkg.pkgDir, "run", "build"], root);
      }
    }
  }

  fs.mkdirSync(outDir, { recursive: true });
  const stageRoot = fs.mkdtempSync(path.join(os.tmpdir(), "smush-sdk-pack-"));

  try {
    const entries: KitPackageEntry[] = [];

    for (const pkg of packages) {
      const distSrc = path.join(pkg.pkgDir, "dist");
      if (!fs.existsSync(distSrc) || !fs.statSync(distSrc).isDirectory()) {
        throw new Error(`${pkg.name}: missing build output directory ${distSrc}`);
      }

      const stagePkgDir = path.join(stageRoot, "stage", pkg.shortName);
      const packOutDir = path.join(stageRoot, "packed", pkg.shortName);
      fs.mkdirSync(stagePkgDir, { recursive: true });
      fs.mkdirSync(packOutDir, { recursive: true });

      copyDirRecursive(distSrc, path.join(stagePkgDir, "dist"));

      const pkgLicenseFile = path.join(pkg.pkgDir, "LICENSE");
      const rootLicenseFile = path.join(root, "LICENSE");
      if (fs.existsSync(pkgLicenseFile)) {
        fs.copyFileSync(pkgLicenseFile, path.join(stagePkgDir, "LICENSE"));
      } else if (fs.existsSync(rootLicenseFile)) {
        fs.copyFileSync(rootLicenseFile, path.join(stagePkgDir, "LICENSE"));
      }

      const readmeFile = path.join(pkg.pkgDir, "README.md");
      if (fs.existsSync(readmeFile)) {
        fs.copyFileSync(readmeFile, path.join(stagePkgDir, "README.md"));
      }

      const stagedManifest = rewriteManifestForKit(pkg.manifest, pkgMap);
      fs.writeFileSync(
        path.join(stagePkgDir, "package.json"),
        `${JSON.stringify(stagedManifest, null, 2)}\n`,
        "utf8",
      );

      runPnpm(["--dir", stagePkgDir, "pack", "--pack-destination", packOutDir], stagePkgDir);

      const packedFiles = fs.readdirSync(packOutDir).filter((f) => f.endsWith(".tgz"));
      if (packedFiles.length !== 1 || !packedFiles[0]) {
        throw new Error(`${pkg.name}: expected 1 packed tarball in ${packOutDir}, found ${packedFiles.length}`);
      }
      const packedTgzPath = path.join(packOutDir, packedFiles[0]);
      const destTgzPath = path.join(outDir, pkg.file);
      const tgzBytes = fs.readFileSync(packedTgzPath);
      fs.writeFileSync(destTgzPath, tgzBytes);

      const integrity = `sha512-${createHash("sha512").update(tgzBytes).digest("base64")}`;
      const license = typeof pkg.manifest.license === "string" && pkg.manifest.license.length > 0
        ? pkg.manifest.license
        : rootLicense;

      entries.push({
        name: pkg.name,
        version: pkg.version,
        file: pkg.file,
        integrity,
        license,
        exports: pkg.manifest.exports ?? {},
      });
    }

    fs.copyFileSync(catalogSrc, path.join(outDir, "catalog.json"));

    const docsDestDir = path.join(outDir, "docs");
    fs.mkdirSync(docsDestDir, { recursive: true });
    const docsSrcDir = path.join(root, "docs", "sdk");
    if (fs.existsSync(docsSrcDir)) {
      const docFiles = fs.readdirSync(docsSrcDir).filter((f) => f.endsWith(".md")).sort();
      for (const file of docFiles) {
        fs.copyFileSync(path.join(docsSrcDir, file), path.join(docsDestDir, file));
      }
    }

    const sdkEntry = entries.find((e) => e.name === "@smush/sdk") ?? entries[0]!;
    const kitManifest: KitManifest = {
      kitVersion: sdkEntry.version,
      packages: entries,
      capabilitiesCatalog: "catalog.json",
      reactVersion: resolveReactVersion(root, packages),
    };

    fs.writeFileSync(
      path.join(outDir, "kit.json"),
      `${JSON.stringify(kitManifest, null, 2)}\n`,
      "utf8",
    );

    return kitManifest;
  } finally {
    fs.rmSync(stageRoot, { recursive: true, force: true });
  }
}

function parseCliArgs(argv: readonly string[]): { outputDir: string; root?: string; skipBuild: boolean } {
  let outputDir = "";
  let root: string | undefined;
  let skipBuild = false;

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--") continue;
    if (arg === "--skip-build") {
      skipBuild = true;
      continue;
    }
    if (arg === "--output" || arg === "-o") {
      const next = argv[++i];
      if (!next) throw new Error(`${arg} requires a directory path`);
      outputDir = next;
      continue;
    }
    if (arg.startsWith("--output=")) {
      outputDir = arg.slice("--output=".length);
      continue;
    }
    if (arg === "--root") {
      const next = argv[++i];
      if (!next) throw new Error("--root requires a directory path");
      root = next;
      continue;
    }
    if (arg.startsWith("--root=")) {
      root = arg.slice("--root=".length);
      continue;
    }
    throw new Error(`unknown argument: ${arg}`);
  }

  if (!outputDir) {
    throw new Error("usage: sdk:pack -- --output DIR [--root DIR] [--skip-build]");
  }
  return { outputDir, root, skipBuild };
}

async function main(): Promise<void> {
  const args = parseCliArgs(process.argv.slice(2));
  const kit = await packKit(args);
  console.log(JSON.stringify({ ok: true, kitVersion: kit.kitVersion, outputDir: path.resolve(args.outputDir), packages: kit.packages.length }));
}

const isEntry =
  process.argv[1] !== undefined &&
  import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href;

if (isEntry) {
  main().catch((err: unknown) => {
    const message = err instanceof Error ? err.message : String(err);
    console.error(`sdk:pack failed: ${message}`);
    process.exitCode = 1;
  });
}
