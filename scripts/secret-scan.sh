#!/usr/bin/env bash
# Secret scan run before every push (and in CI). Fails on any finding.
# Usage: scripts/secret-scan.sh [range]   e.g. origin/main..HEAD (default: commits not on origin/main, or all)
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
cfg=()
[ -f .gitleaks.toml ] && cfg=(--config .gitleaks.toml)
range="${1:-}"
if [ -z "$range" ]; then
  if git rev-parse --verify -q origin/main >/dev/null; then range="origin/main..HEAD"; else range="HEAD"; fi
fi
echo "gitleaks git ($range)"
gitleaks git "${cfg[@]}" --redact --no-banner --log-opts="$range" .
echo "gitleaks dir (working tree, tracked + untracked, excluding ignored)"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
git ls-files -co --exclude-standard -z | xargs -0 -I{} cp --parents {} "$tmp"/ 2>/dev/null || true
gitleaks dir "${cfg[@]}" --redact --no-banner "$tmp"
echo "secret scan: clean"
