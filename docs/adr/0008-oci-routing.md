# ADR-0008 OCI backend routing via loopback-only published ports

Status: accepted (2026-12-03), deviation from BE-03 wording recorded.

Context: BE-03 forbids "automatic exposed host ports". The Smush server runs on the host and must route
authorized backend requests into the rootless container. Rootless Podman's internal networks are not reachable
from the host process without either a published port or entering the network namespace.

Decision: publish the container port only on `127.0.0.1` with a random host port (`-p 127.0.0.1::8080`). The
port is never bound on a non-loopback interface, is not advertised, and every request still passes through the
Smush capability broker (app/device authorization, size and time limits). All other BE-03 hardening applies
(digest-pinned image, `--read-only`, `--cap-drop=all`, `no-new-privileges`, non-root user, pids/memory/cpu
limits, internal network, no host mounts besides the per-app volume).

Consequences: other local processes on the host could reach the loopback port. This is acceptable for the
single-admin homelab model (P-05) and documented in the threat model; a future option is a Unix-socket
transport (`podman run -v <sock dir>`), which removes the TCP port entirely.
