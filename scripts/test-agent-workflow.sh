#!/usr/bin/env bash
# AC-18 gate: execute docs/AGENT-WORKFLOW.md as a script.
#
# Extracts every line starting with "$ " from the fenced ```console``` blocks of
# docs/AGENT-WORKFLOW.md and runs them, literally and in document order, inside
# ONE long-lived bash session (so `cd`, `export` and `$!` behave as they do for
# an agent following the doc) with a throwaway HOME/XDG tree and a throwaway
# project directory. The server is the doc's own `smush serve` line, on a free
# loopback port pair chosen here (SMUSH_AC18_PORT). Values the doc says to
# resolve programmatically ($TOKEN via $TOKEN_FILE, $PASSWORD via $PASSWORD_FILE,
# $SID via $SID_FILE) are resolved by the doc's own lines; the harness only
# re-adopts $SID/$PROJ into its own environment for the assertions.
#
# Output is redacted (no tokens, no password). Prints one PASS/FAIL line per doc
# step plus EVIDENCE/FAIL assertion lines, and exits non-zero if anything failed.
#
# Usage: bash scripts/test-agent-workflow.sh
#   SMUSH_AC18_KEEP=1  keep the scratch root (printed at the end) instead of deleting it
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
DOC=$REPO/docs/AGENT-WORKFLOW.md
T=$(mktemp -d /tmp/ac18-walkthrough.XXXXXX)
LOGS=$T/logs
mkdir -p "$LOGS" "$T/art" "$T/deploy"

SRV_PID=""
PASSWORD=""
SID=""
PROJ_DIR="$T/proj"
FAILURES=0
declare -A SECTION_FAIL SECTION_CMDS SECTION_SEEN

# ---------------------------------------------------------------- redaction --
# Nothing printed from captured output may carry a bootstrap/admin token or the
# admin password (M9-002 discipline): all captured output goes through this.
redact_stream() {
  # token values only (a bare "Token:" label, as in the doc's own sed command,
  # must survive) plus the generated admin password
  local r='s/smush_[A-Za-z0-9_-]{20,}/[redacted]/g; s/Token:[[:space:]]*[A-Za-z0-9_-]{20,}/Token: [redacted]/g'
  if [ -n "${PASSWORD:-}" ]; then
    r="$r; s/$PASSWORD/[redacted]/g"
  fi
  sed -E -e "$r"
}

# ------------------------------------------------------------------ cleanup --
kill_pid() { # stop one adopted PID, by PID only — never pkill/killall/pgrep
  local pid=$1 i
  [ -n "$pid" ] || return 0
  kill -0 "$pid" 2>/dev/null || return 0
  kill "$pid" 2>/dev/null || true
  for ((i = 0; i < 120; i++)); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 0.5
  done
  echo "agent-workflow: pid $pid still alive 60 s after SIGTERM (not escalating, not reaping by name)" >&2
  return 1
}

kill_tree() { # SIGTERM a PID and, recursively, the processes it started
  local root=$1 kid
  for kid in $(ps -eo pid=,ppid= | awk -v p="$root" '$2 == p { print $1 }'); do
    kill_tree "$kid"
  done
  kill_pid "$root"
}

find_serve_pid() { # identify the `smush serve` process the doc backgrounded
  ps -eo pid=,args= | awk '/smush/ && /serve/ && /--listen/ { p = $1 } END { if (p) print p }'
}

cleanup() {
  local rc=$?
  exec 3>&- 2>/dev/null || true
  [ -n "$SRV_PID" ] && kill_pid "$SRV_PID" || true
  [ -n "$SESSION_PID" ] && kill_tree "$SESSION_PID" || true
  if [ "${SMUSH_AC18_KEEP:-0}" = 1 ]; then
    echo "agent-workflow: keeping scratch root $T"
  else
    rm -rf "$T"
  fi
  exit "$rc"
}
trap cleanup EXIT
SESSION_PID=""

# ------------------------------------------------------------------ helpers --
fail() { # fail <section> <detail>
  FAILURES=$((FAILURES + 1))
  SECTION_FAIL[$1]=1
  printf 'FAIL %s: %s\n' "$1" "$2" >&2
}

free_port() { # a free loopback port whose +1 (the preview origin) is free too
  local p
  for _ in $(seq 1 40); do
    p=$((9000 + RANDOM % 900))
    if ! { (exec 3<>"/dev/tcp/127.0.0.1/$p") && (exec 4<>"/dev/tcp/127.0.0.1/$((p + 1))"); } 2>/dev/null; then
      echo "$p"
      return 0
    fi
  done
  return 1
}

# jget <file> <dot.path> — read a JSON field with node (the doc's tooling; no jq).
jget() {
  node --input-type=commonjs -e '
    const j = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
    let v = j;
    for (const k of process.argv[2].split(".")) v = v == null ? v : v[k];
    process.stdout.write(v === null || v === undefined ? "" : (typeof v === "object" ? JSON.stringify(v) : String(v)));
  ' "$1" "$2"
}

copy_as() { # copy_as <src> <dst> — evidence snapshot, tolerated when absent
  [ -n "${1:-}" ] && [ -s "$1" ] && cp "$1" "$2" 2>/dev/null || true
}

# ------------------------------------------------------------- extraction ----
python3 - "$DOC" "$T/cmds.tsv" "$T/sections.tsv" <<'PY'
import re, sys

doc, cmds_path, sections_path = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(doc, encoding="utf-8").read().split("\n")

FENCE = re.compile(r"^```[ \t]*(console|sh)[ \t]*$")
CMD = re.compile(r"^\$ (.*)$")
SECTION = re.compile(r"^## ([0-9]+)\. ?(.*)$")

section, section_title, section_blocks = "", "", ""
sections, cmds = [], []
in_block = False
for line in lines:
    m = SECTION.match(line)
    if m:
        section, section_title = m.group(1), m.group(2).replace("\t", " ").strip()
        sections.append([section, section_title, 0])
        continue
    if line.startswith("```"):
        if not in_block and FENCE.match(line):
            in_block = True
            if sections:
                sections[-1][2] += 1
        elif in_block:
            in_block = False
        continue
    if not in_block:
        continue
    m = CMD.match(line)
    if not m:
        continue
    text = m.group(1).strip()
    # drop a trailing shell comment (unquoted '#', preceded by whitespace)
    out, quote, i = "", "", 0
    while i < len(text):
        c = text[i]
        if quote:
            if c == quote:
                quote = ""
        elif c in "'\"":
            quote = c
        elif c == "#" and text[i - 1] in " \t":
            break
        out += c
        i += 1
    text = out.strip()
    if text:
        cmds.append((section, section_title, text))

with open(cmds_path, "w", encoding="utf-8") as f:
    f.write("".join("%s\t%s\t%s\n" % c for c in cmds))
with open(sections_path, "w", encoding="utf-8") as f:
    for sec, title, blocks in sections:
        f.write("%s\t%s\t%d\n" % (sec, title, blocks))
print("agent-workflow: %d commands extracted from %d runnable blocks in %d steps"
      % (len(cmds), sum(1 for s in sections if s[2]), len(sections)))
PY

[ -s "$T/cmds.tsv" ] || { echo "agent-workflow: nothing extracted from $DOC" >&2; exit 1; }
if awk -F'\t' '$1 == "" || $2 == ""' "$T/cmds.tsv" | grep -q .; then
  echo "agent-workflow: a console block sits outside a numbered step of $DOC" >&2
  awk -F'\t' '$1 == "" || $2 == ""' "$T/cmds.tsv" | head -n 3 >&2
  exit 1
fi
while IFS=$'\t' read -r sec title blocks; do
  SECTION_CMDS[$sec]=0
done <"$T/sections.tsv"

# ------------------------------------------------------------ environment ----
# Playwright looks up its browsers under $HOME/.cache/ms-playwright, and we are
# about to move HOME: keep the pre-existing install reachable (the CI job
# installs chromium exactly the way the e2e-preview job does).
PW_BROWSERS=${PLAYWRIGHT_BROWSERS_PATH:-${XDG_CACHE_HOME:-$HOME/.cache}/ms-playwright}
if [ -d "$PW_BROWSERS" ]; then
  export PLAYWRIGHT_BROWSERS_PATH="$PW_BROWSERS"
fi

# Only the caches and the throwaway HOME/XDG tree are the harness's; the doc's
# step-0 block decides the paths and variables it uses.
export GOCACHE="${GOCACHE:-$(go env GOCACHE)}"
export GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE)}"
export GOPATH="${GOPATH:-$(go env GOPATH)}"
export HOME="$T/home"
export XDG_CONFIG_HOME="$T/xdg-config"
export XDG_DATA_HOME="$T/xdg-data"
export XDG_CACHE_HOME="$T/xdg-cache"
export npm_config_userconfig="$HOME/.npmrc"
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"
unset DISPLAY WAYLAND_DISPLAY SMUSH_HOME SMUSH_SERVER SMUSH_SDK_KIT 2>/dev/null || true
export REPO SMUSH_AC18_T="$T"
SMUSH_AC18_PORT=$(free_port) || { echo "agent-workflow: no free port pair in 9000-9999" >&2; exit 1; }
export SMUSH_AC18_PORT
# paths the doc's step-0 block exports (same values; the harness needs them too)
export SMUSH_TEST_HOME="$T/home" SMUSH_HOME="$T/home" PROJ="$T/proj" ART="$T/art" DEPLOY="$T/deploy"
export TOKEN_FILE="$T/token" PASSWORD_FILE="$T/password" SID_FILE="$T/sid.json" PING_FILE="$T/ping.json"

# one long-lived session, driven through a FIFO: an agent following the doc has
# a persistent shell, and the doc relies on it (cd, export, SRV_PID=$!)
mkfifo "$T/in"
cd "$REPO"   # the doc's step 0 takes the checkout as the starting directory
bash <"$T/in" >"$T/session.out" 2>&1 &
SESSION_PID=$!
exec 3<>"$T/in"
POS=0

TIMED_OUT=0

run_cmd() { # run_cmd <section> <title> <command> — verbatim, in the live session
  local sec=$1 title=$2 cmd=$3 deadline rc buf
  SECTION_SEEN[$sec]=1
  SECTION_CMDS[$sec]=$(( ${SECTION_CMDS[$sec]} + 1 ))
  printf '{ %s; } 0</dev/null\necho __AC18_RC__ $?\n' "$cmd" >&3
  echo "---- [$sec. $title] \$ $(redact_stream <<<"$cmd")" | tee -a "$LOGS/step-$sec.log"
  deadline=$(( $(date +%s) + 600 ))
  buf=""
  while :; do
    local size
    size=$(stat -c %s "$T/session.out" 2>/dev/null || echo 0)
    if [ "$size" -gt "$POS" ]; then
      buf+=$(tail -c +"$((POS + 1))" "$T/session.out"; printf x)
      buf=${buf%x}
      POS=$size
    fi
    case $buf in
      *__AC18_RC__*) break ;;
    esac
    if [ "$(date +%s)" -gt "$deadline" ]; then
      TIMED_OUT=1
      rc=124
      buf+=$'\n'"agent-workflow: command timed out after 600 s; last session output:"
      buf+=$'\n'"$(tail -c 2000 "$T/session.out")"
      break
    fi
    sleep 0.2
  done
  rc=$(printf '%s' "$buf" | sed -nE 's/.*__AC18_RC__ ([0-9]+).*/\1/p' | tail -n 1)
  [ -n "$rc" ] || { rc=124; TIMED_OUT=1; }
  buf=$(printf '%s' "$buf" | sed -E 's/__AC18_RC__ [0-9]+//')
  printf '%s\n' "$buf" | redact_stream | tee -a "$LOGS/step-$sec.log"
  if [ "$rc" != 0 ]; then
    SECTION_FAIL[$sec]=1
    printf '     (exit %s)\n' "$rc" | tee -a "$LOGS/step-$sec.log" >&2
    if [ "$TIMED_OUT" = 1 ]; then
      echo "agent-workflow: aborting the run on the timeout" >&2
      report_steps
      exit 1
    fi
    case $sec in
      0 | 1 | 2)
        echo "agent-workflow: step $sec is a prerequisite; aborting the run" >&2
        report_steps
        exit 1
        ;;
    esac
  fi
}

report_steps() {
  local sec title blocks ok
  while IFS=$'\t' read -r sec title blocks; do
    ok=1
    [ -n "${SECTION_CMDS[$sec]:-}" ] || SECTION_CMDS[$sec]=0
    [ -z "${SECTION_FAIL[$sec]:-}" ] || ok=0
    if [ "${SECTION_CMDS[$sec]}" = 0 ]; then
      printf 'SKIP %s (no runnable console block: illustrative or needs a paired device)\n' "$title"
      continue
    fi
    [ -n "${SECTION_SEEN[$sec]:-}" ] || ok=0
    if [ "$ok" = 1 ]; then
      printf 'PASS %s (%s commands)\n' "$title" "${SECTION_CMDS[$sec]}"
    else
      printf 'FAIL %s (step %s)\n' "$title" "$sec"
      FAILURES=$((FAILURES + 1))
    fi
  done <"$T/sections.tsv"
}

# ------------------------------------------------------------------ run doc --
# Hooks run once per step, after that step's last console block, so evidence is
# taken at the point the doc reaches it.
section_hook() { # section_hook <section>
  local sec=$1 sid
  case "$sec" in
    1) # the doc backgrounded its server: adopt the PID for the exit trap
      SRV_PID=$(find_serve_pid)
      [ -n "$SRV_PID" ] || { echo "agent-workflow: could not identify the serve PID" >&2; exit 1; }
      echo "     (adopted server pid $SRV_PID on port $SMUSH_AC18_PORT)"
      [ -s "$T/token" ] || fail 1 "no one-time bootstrap token was captured from \$SERVE1"
      ;;
    2) # the doc restarted the server on $T/serve2.log
      SERVE_LOG="$T/serve2.log"
      SRV_PID=$(find_serve_pid)
      PASSWORD=$(cat "$T/password" 2>/dev/null || true)
      ;;
    6) copy_as "$ART/build.json" "$T/build-step6.json" ;;
    7)
      copy_as "$DEPLOY/7.json" "$T/deploy-step7.json"
      copy_as "$PING_FILE" "$T/ping-step7.json"
      ;;
    8)
      copy_as "$SID_FILE" "$T/sid-step8.json"
      sid=$(jget "$SID_FILE" data.id)
      if printf '%s' "$sid" | grep -Eq '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'; then
        SID=$sid
        export SID
      else
        fail 8 "preview start wrote no session UUID to \$SID_FILE (got '$sid')"
      fi
      ;;
    9)
      copy_as "$ART/preview.png" "$T/preview-step9.png"
      copy_as "$ART/logs.json" "$T/logs-step9.json"
      ;;
    10)
      copy_as "$SID_FILE" "$T/sid-step10.json"
      copy_as "$PING_FILE" "$T/ping-step10.json"
      sid=$(jget "$T/sid-step10.json" data.id)
      [ -n "$sid" ] && SID=$sid && export SID
      ;;
    12)
      rm -rf "$T/skills-install"
      cp -a "$PROJ/.agents" "$T/skills-install" 2>/dev/null || true
      ;;
  esac
}

CUR_SEC=""
while IFS=$'\t' read -r sec title cmd; do
  if [ -n "$CUR_SEC" ] && [ "$CUR_SEC" != "$sec" ]; then
    section_hook "$CUR_SEC"
  fi
  CUR_SEC=$sec
  run_cmd "$sec" "$title" "$cmd"
done <"$T/cmds.tsv"
[ -n "$CUR_SEC" ] && section_hook "$CUR_SEC"

# ------------------------------------------------------- final assertions ----
# (a) the fix + redeploy happened: >= 2 generations, the newest >= 2
deploy_gens=$( { cat "$T/deploy-step7.json" 2>/dev/null || true
                 cat "$LOGS/step-7.log" "$LOGS/step-10.log" 2>/dev/null || true; } |
  sed -nE 's/.*uploaded generation ([0-9]+).*/\1/p; s/.*"generation":([0-9]+).*/\1/p' |
  sort -n | uniq | tr '\n' ' ')
deploys=$(printf '%s\n' $deploy_gens | grep -c . || true)
top_gen=$(printf '%s\n' $deploy_gens | grep . | tail -n 1)
if [ "${deploys:-0}" -ge 2 ] && [ "${top_gen:-0}" -ge 2 ]; then
  echo "EVIDENCE step 7/10: generations deployed [$deploy_gens] (>= 2 deploys, highest >= 2)"
else
  fail 7 "deploy JSONs recorded generations [$deploy_gens]; need >= 2 deploys, highest >= 2"
fi

gen8=$(jget "$T/sid-step8.json" data.generation)
if [ "${gen8:-0}" -ge 2 ]; then
  echo "EVIDENCE step 8: first preview session served generation $gen8 (>= 2)"
else
  fail 8 "preview start served generation ${gen8:-none}, expected >= 2"
fi

gen10=$(jget "$T/sid-step10.json" data.generation)
latest=$(jget "$T/ping-step10.json" data.latestGeneration)
if [ "${gen10:-0}" -ge 2 ] && [ "${gen10:-0}" -gt "${gen8:-0}" ]; then
  echo "EVIDENCE step 10: post-fix preview served generation $gen10 (step 8 served $gen8); app record latestGeneration=$latest"
else
  fail 10 "post-fix preview served generation ${gen10:-none} (step 8 served ${gen8:-none})"
fi
if [ "${latest:-0}" -ge 2 ]; then
  echo "EVIDENCE step 10: apps inspect reports latestGeneration=$latest"
else
  fail 10 "apps inspect reports latestGeneration=${latest:-none}, expected >= 2"
fi

# (b) `smush ui snapshot` shows the tapped state after each tap
for s in 9 10; do
  if awk '/\$ smush ui snapshot/{after=1; next} after && /^e[0-9]+ text "1"$/{ok=1} END{exit !ok}' \
      "$LOGS/step-$s.log" 2>/dev/null; then
    echo "EVIDENCE step $s: ui snapshot shows the tapped state (text \"1\")"
  else
    fail "$s" "ui snapshot never showed the tapped state (text \"1\")"
  fi
done

# (c) the screenshot PNG exists and is a non-empty PNG
if [ -s "$T/preview-step9.png" ]; then
  magic=$(od -An -tx1 -N8 "$T/preview-step9.png" | tr -d ' \n')
  if [ "$magic" = 89504e470d0a1a0a ]; then
    echo "EVIDENCE step 9: screenshot $(wc -c <"$T/preview-step9.png") bytes, PNG magic ok"
  else
    fail 9 "preview.png is not a PNG (magic $magic)"
  fi
else
  fail 9 "no non-empty screenshot at \$ART/preview.png (art dir: $(ls -l "$T/art" 2>/dev/null | tr '\n' ' '))"
fi

if grep -q '"message"' "$T/logs-step9.json" 2>/dev/null; then
  echo "EVIDENCE step 9: ui logs: $(head -c 150 "$T/logs-step9.json")"
else
  fail 9 "\$ART/logs.json carries no log entries: $(head -c 150 "$T/logs-step9.json" 2>/dev/null)"
fi

# (d) the skill install wrote the skill files (step 12 uninstalls them again)
sk=$T/skills-install/skills/smush-app-development
if [ -s "$sk/SKILL.md" ] && [ -s "$sk/.smush-skill.json" ] &&
   [ -s "$sk/references/sdk.md" ] && [ -s "$sk/references/troubleshooting.md" ]; then
  echo "EVIDENCE step 12: skill install wrote SKILL.md, .smush-skill.json and 2 reference files"
else
  fail 12 "skill files missing after smush skills install ($(find "$sk" -type f 2>/dev/null | tr '\n' ' '))"
fi

report_steps

if [ "$FAILURES" -ne 0 ]; then
  # keep redacted evidence for humans/CI (logs + the artifacts the doc wrote)
  EV=$REPO/.work-agent-workflow
  rm -rf "$EV"
  mkdir -p "$EV"
  redact_stream <"$T/session.out" >"$EV/session.out" 2>/dev/null || true
  cp -a "$LOGS" "$EV/logs" 2>/dev/null || true
  cp -a "$T/art" "$EV/art" 2>/dev/null || true
  cp -a "$T/deploy" "$EV/deploy" 2>/dev/null || true
  for f in sid-step8.json sid-step10.json ping-step7.json ping-step10.json deploy-step7.json build-step6.json; do
    copy_as "$T/$f" "$EV/$f"
  done
  echo "AGENT WORKFLOW TEST FAILED ($FAILURES failing step/assertion(s)); evidence in $EV" >&2
  exit 1
fi
echo "AGENT WORKFLOW TEST PASSED"
