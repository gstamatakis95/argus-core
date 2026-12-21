#!/usr/bin/env bash
# Run the workbench browser suites (core/tests/ui/*.js), each against a fresh `ontosvc demo` of its own.
#
#   tools/ui-suites.sh                 # all 11 suites on the embedded store
#   tools/ui-suites.sh smoke ask       # some of them
#   SETTLE_MS=2000 ONTOSVC_DATABASE_URL=... tools/ui-suites.sh   # against another store (the demo uses --db)
#
# Needs Node 18+ and Playwright (NODE_PATH pointing at a node_modules with `playwright`). Screenshots go to
# ${UI_SHOTS:-/tmp/ui-shots}/<suite>. Exit code: the number of failed suites.
set -u
cd "$(dirname "$0")/.."
declare -A ARGS=(
  [alerts]="--domain temporal" [ask]="--domain temporal --backdate" [graph]="" [knowledge]="--domain knowledge"
  [learning]="--domain insurance_claims" [smoke]="" [standards]="" [team]="" [temporal]="--domain temporal"
  [timeline]="--domain temporal" [uploads]=""
)
suites=("$@")
[ ${#suites[@]} -eq 0 ] && suites=(alerts ask graph knowledge learning smoke standards team temporal timeline uploads)
work=$(mktemp -d)
shots=${UI_SHOTS:-/tmp/ui-shots}
export NODE_PATH=${NODE_PATH:-/opt/node-tools/node_modules}
export NO_PROXY=${NO_PROXY:-localhost,127.0.0.1}
port=${UI_PORT:-8790}
failed=0
# One suite against a fresh demo database on its own port. Returns the suite's exit code.
run_one() {
  local s=$1 port=$2 db=${UI_DB_URL:-"sqlite:///$work/$1-$2.db"} env_extra=() pid rc
  [ "$s" = team ] && env_extra=(ONTOSVC_DEMO_ALERTS=0)
  env "${env_extra[@]}" ontosvc demo --db "$db" ${ARGS[$s]} --port "$port" >"$work/$s.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 240); do curl -sf "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break; sleep 1; done
  mkdir -p "$shots/$s"
  node "core/tests/ui/$s.js" "http://127.0.0.1:$port" "$shots/$s" >"$work/$s.out" 2>&1
  rc=$?
  kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
  return $rc
}

for s in "${suites[@]}"; do
  if run_one "$s" "$port"; then
    echo "PASS $s"
  else
    echo "first try of $s failed:"; tail -n 15 "$work/$s.out"
    port=$((port + 1))
    if [ "${UI_RETRIES:-1}" -gt 0 ] && run_one "$s" "$port"; then
      echo "PASS $s (on a second try with a fresh demo: flaky, see the first try above)"
    else
      echo "FAIL $s (log: $work/$s.out, server: $work/$s.log)"; tail -n 15 "$work/$s.out"; failed=$((failed + 1))
    fi
  fi
  port=$((port + 1))
done
echo "browser suites: $(( ${#suites[@]} - failed )) of ${#suites[@]} passed"
exit "$failed"
