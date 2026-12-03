import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const pkgRoot = path.resolve(__dirname, "..");
const port = Number(process.env["HOST_PORT"] ?? "9642");

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".wasm": "application/wasm",
};

const server = http.createServer((req, res) => {
  const urlPath = (req.url ?? "/").split("?")[0] ?? "/";
  let filePath;
  if (urlPath === "/" || urlPath === "/host.html") {
    filePath = path.join(pkgRoot, "e2e", "host.html");
  } else if (urlPath.startsWith("/dist/")) {
    const rel = path.normalize(urlPath.slice(1)).replace(/^(\.\.(\/|\\|$))+/, "");
    filePath = path.join(pkgRoot, rel);
  } else {
    res.writeHead(404);
    res.end("Not found");
    return;
  }

  if (!filePath.startsWith(pkgRoot) || !fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
    res.writeHead(404);
    res.end("Not found");
    return;
  }

  const ext = path.extname(filePath);
  res.writeHead(200, { "Content-Type": MIME[ext] ?? "application/octet-stream" });
  fs.createReadStream(filePath).pipe(res);
});

server.listen(port, "127.0.0.1", () => {
  console.log(`host-server listening on http://127.0.0.1:${port}`);
});
