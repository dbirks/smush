#!/usr/bin/env bash
# M9-001 / AC-20 regression: prove the push-gate scanner (scripts/secret-scan.sh ->
# gitleaks with .gitleaks.toml) still REPORTS a secret planted under protocol/fixtures/
# (the allowlists must not blanket-cover the fixture tree) while the existing
# allowlisted DPoP proof and release signing-key fixtures stay allowed.
#
# Everything runs in throwaway repos created with `git init` under mktemp -d; this
# script never touches the real repo's git state. The fake secrets are assembled from
# fragments at runtime so this file itself does not contain a pattern-matching secret
# (a self-check below enforces that). Fake values are obviously synthetic (FAKE labels,
# digit runs); no real credential appears anywhere.
set -uo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root" || exit 1
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

rc=0
fail() {
  echo "test-secret-scan: FAIL: $*" >&2
  rc=1
}
ok() {
  echo "test-secret-scan: ok: $*"
}

# ---- fake secrets, assembled from fragments so no scanner-visible literal ----
# Fake GitHub personal access token: "ghp_" + 36 alphanumeric characters.
g1='gh'
g2='p_'
g3='11FAKE'
g4='fakeFAKEFAKEfake'
g5='FAKEfakeFAKE'
g6='11'
fake_pat="$g1$g2$g3$g4$g5$g6"
# Fake Slack bot token: "xoxb-" + 12 digits + "-" + 13 digits + "-" + 24 alnum.
s1='xox'
s2='b-'
s3='123456789012'
s4='1234567890123'
s5='FAKEfakeFAKEfakeFAKE1234'
fake_slack="$s1$s2$s3-$s4-$s5"
unset g1 g2 g3 g4 g5 g6 s1 s2 s3 s4 s5

# The script's own text must not contain either assembled secret, otherwise the
# working-tree scan of the real repo would start failing.
for needle in "$fake_pat" "$fake_slack"; do
  if grep -qF -- "$needle" "$0"; then
    fail "this script contains a literal fake secret; build it from fragments"
    exit 1
  fi
done

# ---- scan helpers, mirroring scripts/secret-scan.sh (range fallback: HEAD) ----
scan_git() { # scan_git <repo dir> <report file> -> gitleaks exit code
  (cd "$1" && gitleaks git --config .gitleaks.toml --redact --no-banner \
    -f json -r "$2" --log-opts=HEAD .) >/dev/null 2>&1
  echo $?
}
scan_head_tree() { # scan_head_tree <repo dir> <report file>: dir mode on committed tree
  local x rc_
  x="$(mktemp -d)"
  (cd "$1" && git archive HEAD) | tar -x -C "$x" 2>/dev/null
  (cd "$1" && gitleaks dir --config .gitleaks.toml --redact --no-banner \
    -f json -r "$2" "$x") >/dev/null 2>&1
  rc_=$?
  rm -rf "$x"
  echo "$rc_"
}
report_has() {
  [ -f "$1" ] && grep -qF -- "$2" "$1"
}
report_lacks() {
  ! [ -f "$1" ] || ! grep -qF -- "$2" "$1"
}

commit_all() { # commit_all <repo dir>
  (cd "$1" && git add -A && git -c user.name=test -c user.email=test@example.invalid \
    commit -q -m "test-secret-scan fixture")
}

# ---- repo 1: allowlisted fixtures PLUS one planted fake secret per directory ----
leak="$tmp/leak"
git init -q -b main "$leak"
cp .gitleaks.toml "$leak/"
mkdir -p "$leak/protocol/fixtures/dpop" "$leak/protocol/fixtures/bridge" \
  "$leak/protocol/fixtures/releases"
# real allowlisted fixtures, so the run also proves the allowlist keeps working
# while a leak elsewhere in the same tree is reported.
cp protocol/fixtures/dpop/proof-valid.json protocol/fixtures/dpop/proof-bad-alg.json \
  "$leak/protocol/fixtures/dpop/"
cp protocol/fixtures/releases/test-signing-key.txt "$leak/protocol/fixtures/releases/"
cat >"$leak/protocol/fixtures/dpop/new-fixture.json" <<EOF
{
  "description": "TEST ONLY - synthetic fake GitHub PAT written by scripts/test-secret-scan.sh; not a real credential",
  "access_token": "$fake_pat"
}
EOF
cat >"$leak/protocol/fixtures/bridge/fake-secret.json" <<EOF
{
  "description": "TEST ONLY - synthetic fake Slack bot token written by scripts/test-secret-scan.sh; not a real credential",
  "bot_token": "$fake_slack"
}
EOF
commit_all "$leak" || fail "could not commit in temp leak repo"

for mode in git head-tree; do
  case "$mode" in
  git) rep="$tmp/leak-git.json"; got=$(scan_git "$leak" "$rep") ;;
  head-tree) rep="$tmp/leak-dir.json"; got=$(scan_head_tree "$leak" "$rep") ;;
  esac
  if [ "$got" = "0" ]; then
    fail "planted fake secrets under protocol/fixtures were NOT flagged ($mode mode); allowlists may have grown too broad"
    continue
  fi
  ok "$mode mode: scan exits non-zero on planted fixtures"
  if report_has "$rep" 'protocol/fixtures/dpop/new-fixture.json'; then
    ok "$mode mode: dpop/new-fixture.json reported"
  else
    fail "$mode mode: fake secret in protocol/fixtures/dpop not reported"
  fi
  if report_has "$rep" 'protocol/fixtures/bridge/fake-secret.json'; then
    ok "$mode mode: bridge/fake-secret.json reported"
  else
    fail "$mode mode: fake secret in second fixture dir not reported"
  fi
  # the allowlist must not be widened by proximity: allowlisted files stay unreported
  if report_lacks "$rep" 'protocol/fixtures/dpop/proof-valid.json'; then
    ok "$mode mode: allowlisted DPoP proof not reported"
  else
    fail "$mode mode: allowlisted DPoP proof fixture was reported"
  fi
  if report_lacks "$rep" 'protocol/fixtures/releases/test-signing-key.txt'; then
    ok "$mode mode: allowlisted release key not reported"
  else
    fail "$mode mode: allowlisted release signing-key fixture was reported"
  fi
done

# ---- repo 2: ONLY the allowlisted fixtures -> scan must stay clean ----
clean="$tmp/allowlist"
git init -q -b main "$clean"
cp .gitleaks.toml "$clean/"
mkdir -p "$clean/protocol/fixtures/dpop" "$clean/protocol/fixtures/releases"
cp protocol/fixtures/dpop/proof-*.json "$clean/protocol/fixtures/dpop/"
cp protocol/fixtures/releases/test-signing-key.txt "$clean/protocol/fixtures/releases/"
commit_all "$clean" || fail "could not commit in temp allowlist repo"

got=$(scan_git "$clean" "$tmp/clean-git.json")
if [ "$got" = "0" ]; then
  ok "git mode: existing allowlisted fixtures scan clean"
else
  fail "allowlisted DPoP/release fixtures reported as leaks in git mode (exit $got)"
fi
got=$(scan_head_tree "$clean" "$tmp/clean-dir.json")
if [ "$got" = "0" ]; then
  ok "head-tree mode: existing allowlisted fixtures scan clean"
else
  fail "allowlisted DPoP/release fixtures reported as leaks in head-tree mode (exit $got)"
fi

if [ "$rc" = "0" ]; then
  echo "test-secret-scan: ok (fixture leak detection + allowlist regression)"
fi
exit "$rc"
