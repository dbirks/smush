# Server performance observations

These are observations from one Linux run, not capacity guarantees. Host: Intel Core i7-7700 @ 3.60 GHz, 8 logical CPUs, 16,226,876 kB RAM (`/proc/meminfo`), Linux 7.3.6-arch1-1, Go `go1.27.4-X:nodwarf5 linux/amd64`. Collected with `lscpu`, `rg MemTotal /proc/meminfo`, `uname -sr`, and `go version`.

| Measurement | Result | Method / limitation |
| --- | --- | --- |
| Empty server startup | 24 ms | One exec-to-HTTP-200 sample, loopback, includes curl polling; binary built beforehand with CGO disabled. |
| Startup with 50 app rows | 36 ms | One sample after initializing the same data directory and inserting 50 app rows; warm filesystem and database. |
| HTTP, jobs, objects, example builds, backend engine | `/healthz` p50=92.6µs p95=247.4µs p99=460.5µs (n=100); `/api/v1/auth/me` p50=249.5µs p95=1.75ms p99=9.09ms (n=100); object put/get 64 KiB p50=286µs/83.2µs (n=30), 1 MiB p50=3.23ms/868µs (n=30); job submit-to-success p50=13.33ms p95=21.21ms p99=30.16ms (n=100); wasm prepare 600.7ms; wasm invoke p50=5.03ms p95=5.90ms p99=6.16ms (n=30) | `SMUSH_PERF=1 go test -v -count=1 ./internal/perf/` (without `-race`); `build hello` and `build counter` skipped because example workspace symlink `../../packages/runtime/dist/bridge.js` escapes project dir under B-02 containment. |

Commands: `scripts/perf-server.sh` and `SMUSH_PERF=1 go test -v -count=1 ./internal/perf/`. The script selects random ports, creates temporary state, builds the executable, polls `/healthz`, and shuts down by PID. The application exposes health at `/healthz`, not `/api/v1/healthz`. Startup includes process launch and polling overhead; it is not a distribution. The load test sets up 10 synthetic device rows, 50 app rows, and five job submitters; it reports nearest-rank p50/p95/p99 with sample counts. HTTP and object operations run while jobs are being submitted, but the finite jobs may finish before all samples. The object puts use distinct content, and get timings include reading and validating the returned bytes. Build timings exclude project loading. The backend invocation includes a fresh guest and handler execution; prepare includes compilation and a guest, so neither isolates instance creation. The admin session is synthetic (`dev` scope). These tests do not exercise device traffic or sustained load.

The independent `CGO_ENABLED=1 go test -v -race -count=1 ./internal/backend/...` run passes all `internal/backend/oci` (1.017s) and `internal/backend/wasm` (13.900s) tests.

## Not measured here

Watch and phone cold start, tap-to-render p95, JavaScript heap, and battery require simulator or hardware instrumentation and were not measured. No simulator or hardware result is claimed.
