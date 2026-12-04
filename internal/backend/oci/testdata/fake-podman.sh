#!/bin/sh
# Fake rootless podman used by shim_test.go.
#
# It records the argv of every invocation (one record per call: argument count,
# then one line per argument) and answers with canned output, so the OCI driver
# can be tested for the exact flags it passes and for its failure handling
# without a real podman, containers or network access.
#
# Environment (all values are controlled by the test):
#   FAKE_PODMAN_LOG       required. File the argv records are appended to.
#   FAKE_PODMAN_ROOTLESS  stdout for `info --format json`: 1 (default) or 0.
#   FAKE_PODMAN_INFO      raw stdout for `info` (overrides ROOTLESS; use "{" to
#                         simulate unparseable output).
#   FAKE_PODMAN_FAIL      `;`- separated commands that must fail with exit 3,
#                         e.g. "run" or "network create;port". Matching uses the
#                         first argument, or the first two for
#                         container/network/volume sub-commands.
#   FAKE_PODMAN_PORT      stdout for `port`, default 127.0.0.1:18080. May be set
#                         empty to simulate no published port.
#   FAKE_PODMAN_LOGS      stdout for `logs` (may contain newlines).
#   FAKE_PODMAN_EXISTS    exit code for `container|network|volume exists`,
#                         default 1 (the object is absent).
set -u

log=${FAKE_PODMAN_LOG:?FAKE_PODMAN_LOG must name the argv recording file}
rootless=${FAKE_PODMAN_ROOTLESS:-1}
fails=${FAKE_PODMAN_FAIL:-}
info=${FAKE_PODMAN_INFO-}
port=${FAKE_PODMAN_PORT-127.0.0.1:18080}
logs=${FAKE_PODMAN_LOGS-}
exists=${FAKE_PODMAN_EXISTS:-1}

rec=$(printf '%s\n' "$#" "$@")
printf '%s\n' "$rec" >>"$log"

sub=${1:-}
key=$sub
case "$sub" in
container | network | volume) key="$sub ${2:-}" ;;
esac

case ";$fails;" in
*";$key;"*)
    printf 'fake podman: forced failure for %s\n' "$key" >&2
    exit 3
    ;;
esac

case "$key" in
info)
    if [ -n "$info" ]; then
        printf '%s\n' "$info"
    else
        case "$rootless" in
        1 | true) want=true ;; *) want=false ;; esac
        printf '{"host":{"security":{"rootless":%s}}}\n' "$want"
    fi
    ;;
run) printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n' ;;
port) printf '%s\n' "$port" ;;
logs)
    if [ -n "$logs" ]; then printf '%s\n' "$logs"; fi
    ;;
*' exists') exit "$exists" ;;
esac
exit 0
