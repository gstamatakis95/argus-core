#!/usr/bin/env bash
# Run the workbench browser suites (tests/ui/*.js), each against a fresh `argus demo` (the Go service) on a
# Postgres database of its own, created for the run and dropped after it.
#
#   UI_PG_URL=postgres://argus:argus@localhost:5432/postgres?sslmode=disable tools/ui-suites.sh   # all 22 suites
#   UI_PG_URL=... tools/ui-suites.sh smoke ask                                                     # some of them
#   UI_PG_URL=memory:// tools/ui-suites.sh                                                         # no server
#
# UI_PG_URL (else ARGUS_TEST_DATABASE_URL) names a database the script can connect to with psql and create others
# from. UI_OS_URL (opensearch+http://localhost:59201) is the OpenSearch they search in, not used with memory://. Each
# suite's database has the same URL with another name. ARGUS_BIN uses a built binary instead of
# building ./cmd/argus. Needs Go, psql, Node 18+ and Playwright (NODE_PATH pointing at a node_modules with
# `playwright`). Screenshots go to ${UI_SHOTS:-/tmp/ui-shots}/<suite>. Exit code: the number of failed suites.
set -u
cd "$(dirname "$0")/.."
declare -A ARGS=(
  [alerts]="--domain temporal" [ask]="--domain temporal --backdate" [graph]="" [knowledge]="--domain knowledge"
  [learning]="--domain insurance_claims" [smoke]="" [standards]="" [team]="" [temporal]="--domain temporal"
  [timeline]="--domain temporal" [uploads]="" [reasoner]="" [namespaces]="" [suggestions]="" [tests]="" [automations]="" [samples]="" [methods]="" [people]="" [connect]="" [signin]="" [password]=""
)
suites=("$@")
[ ${#suites[@]} -eq 0 ] && suites=(alerts ask automations connect graph knowledge learning methods namespaces password people reasoner samples signin smoke standards suggestions team temporal tests timeline uploads)
base=${UI_PG_URL:-${ARGUS_TEST_DATABASE_URL:-}}
if [ -z "$base" ]
then
  echo "set UI_PG_URL to a Postgres URL (postgres://user:pass@host:port/db?...) the suites' databases are made from" >&2
  exit 1
fi
os=${UI_OS_URL:-opensearch+http://localhost:59201}
work=$(mktemp -d)
shots=${UI_SHOTS:-/tmp/ui-shots}
export NODE_PATH=${NODE_PATH:-/opt/node-tools/node_modules}
export NO_PROXY=${NO_PROXY:-localhost,127.0.0.1}
port=${UI_PORT:-8790}
argus=${ARGUS_BIN:-$work/argus}
if [ -z "${ARGUS_BIN:-}" ] && ! go build -o "$argus" ./cmd/argus
then
  echo "cannot build ./cmd/argus" >&2
  exit 1
fi
failed=0
# The URL of another database on the same server.
db_url() {
  echo "$base" | sed -E "s#^([a-z]+://[^/?]*)(/[^?]*)?#\1/$1#"
}
# One suite against a fresh demo database on its own port. Returns the suite's exit code.
run_one() {
  local s=$1 port=$2 db="ui_$1_$2_$$" env_extra=() flags=() pid rc plugin=
  [ "$s" = team ] && flags=(--alerts=false)
  # nobody signs in and the tests act as people of the demo's team, but for the two suites about signing in
  case $s in signin | password) ;; *) flags+=(--team --set sign_in.open=true) ;; esac
  # a rule calls a web hook on this machine, and the key of the web hook is stored
  [ "$s" = automations ] && env_extra=("ARGUS_SECRETS_KEY=$(head -c 32 /dev/urandom | base64)") flags+=(--set automations.private_hosts=true)
  # people sign in with a provider in another process
  if [ "$s" = signin ]
  then
    node tests/ui/plugins/identity.js $((port + 500)) >"$work/$s.plugin.log" 2>&1 &
    plugin=$!
    sleep 1
    flags=(--set "sign_in.plugins=[http://127.0.0.1:$((port + 500))]" --set 'sign_in.owners=[ann@example.org]')
  fi
  [[ $base == memory:* || -n ${ARGUS_BIN:-} ]] || flags+=(--set "search_url=$os?prefix=$db")
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" -c "CREATE DATABASE $db" >"$work/$s.db.log" 2>&1 || {
    echo "cannot create database $db:"
    cat "$work/$s.db.log"
    return 1
  }
  # the suites expect no model: credentials of the environment are not passed to the demo
  env -u ANTHROPIC_API_KEY -u OPENAI_API_KEY "${env_extra[@]}" \
    ARGUS_DATABASE_URL="$(db_url "$db")" "$argus" demo --addr "127.0.0.1:$port" "${flags[@]}" ${ARGS[$s]} >"$work/$s.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 240)
  do
    curl -sf "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break
    kill -0 "$pid" 2>/dev/null || break
    sleep 1
  done
  mkdir -p "$shots/$s"
  node "tests/ui/$s.js" "http://127.0.0.1:$port" "$shots/$s" >"$work/$s.out" 2>&1
  rc=$?
  kill "$pid" $plugin 2>/dev/null
  wait "$pid" 2>/dev/null
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" >/dev/null 2>&1
  [[ $base == memory:* || -n ${ARGUS_BIN:-} ]] || curl -s -X DELETE "${os#*+}/$db-*" >/dev/null
  return $rc
}

for s in "${suites[@]}"
do
  if run_one "$s" "$port"
  then
    echo "PASS $s"
  else
    echo "first try of $s failed:"
    tail -n 15 "$work/$s.out"
    port=$((port + 1))
    if [ "${UI_RETRIES:-1}" -gt 0 ] && run_one "$s" "$port"
    then
      echo "PASS $s (on a second try with a fresh demo: flaky, see the first try above)"
    else
      echo "FAIL $s (log: $work/$s.out, server: $work/$s.log)"
      tail -n 15 "$work/$s.out"
      failed=$((failed + 1))
    fi
  fi
  port=$((port + 1))
done
echo "browser suites: $(( ${#suites[@]} - failed )) of ${#suites[@]} passed"
exit "$failed"
