#!/usr/bin/env bash
# Run the workbench browser suites (tests/ui/*.js), each against a fresh `argus demo` (the Go service) on a
# Postgres database of its own, created for the run and dropped after it.
#
#   UI_PG_URL=postgres://argus:argus@localhost:5432/postgres?sslmode=disable tools/ui-suites.sh   # every suite
#   UI_PG_URL=... tools/ui-suites.sh smoke ask                                                     # some of them
#   UI_PG_URL=memory:// tools/ui-suites.sh                                                         # no server
#
# UI_PG_URL (else ARGUS_TEST_DATABASE_URL) names a database the script can connect to with psql and create others
# from. UI_OS_URL (opensearch+http://localhost:59201) is the OpenSearch they search in, without it the program decides.
# Each suite's database has the same URL with another name. ARGUS_BIN uses a built binary instead of
# building ./cmd/argus. UI_JOBS suites run side by side (4). After every suite has passed, tools/uicover lists the
# controls that none of them used, and the run fails when there are any. Needs Go, psql, Node 18+ and Playwright
# (NODE_PATH pointing at a node_modules with `playwright`). Screenshots go to ${UI_SHOTS:-/tmp/ui-shots}/<suite>. Exit
# code: the number of failed suites.
set -u
cd "$(dirname "$0")/.."
# What a suite needs beside the plain demo.
declare -A ARGS=(
  [alerts]="--domain temporal" [all-alerts]="--domain temporal" [all-links]="--domain temporal --backdate"
  [all-time]="--domain temporal --backdate" [ask]="--domain temporal --backdate" [knowledge]="--domain knowledge"
  [learning]="--domain insurance_claims" [temporal]="--domain temporal" [timeline]="--domain temporal"
)
suites=("$@")
[ ${#suites[@]} -eq 0 ] && mapfile -t suites < <(basename -s .js tests/ui/*.js)
base=${UI_PG_URL:-${ARGUS_TEST_DATABASE_URL:-}}
if [ -z "$base" ]
then
  echo "set UI_PG_URL to a Postgres URL (postgres://user:pass@host:port/db?...) the suites' databases are made from" >&2
  exit 1
fi
os=${UI_OS_URL:-}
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
# The URL of another database on the same server.
db_url() {
  echo "$base" | sed -E "s#^([a-z]+://[^/?]*)(/[^?]*)?#\1/$1#"
}
# One suite against a fresh demo database on its own port. Returns the suite's exit code.
run_one() {
  local s=$1 port=$2 db="ui_${1//-/_}_$2_$$" env_extra=() flags=() pid rc plugin=
  [ "$s" = team ] && flags=(--alerts=false)
  # the suites count what is there, so only the one about the sample gets it like a new user does
  [ "$s" = samples ] || flags+=(--set no_sample=true)
  # nobody signs in and the tests act as people of the demo's team, but for the suites about signing in
  case $s in signin | all-signin | password) ;; *) flags+=(--team --set sign_in.open=true) ;; esac
  # a rule calls a web hook on this machine, and the key of the web hook is stored
  [[ $s == *automations ]] && env_extra=("ARGUS_SECRETS_KEY=$(head -c 32 /dev/urandom | base64)") flags+=(--set automations.private_hosts=true)
  # people sign in with a provider in another process
  if [[ $s == *signin ]]
  then
    node tests/ui/plugins/identity.js $((port + 500)) >"$work/$s.plugin.log" 2>&1 &
    plugin=$!
    sleep 1
    flags=(--set "sign_in.plugins=[http://127.0.0.1:$((port + 500))]" --set 'sign_in.owners=[ann@example.org]' --set 'sign_in.creators=[dana@example.org]')
  fi
  # a stand-in for a language model, which answers as one of three
  if [[ $s == all-clusterlabels || $s == all-models ]]
  then
    node tests/ui/plugins/model.js $((port + 700)) >"$work/$s.plugin.log" 2>&1 &
    plugin=$!
    # people add providers with keys, which are stored, and the stand-in is on this machine
    env_extra=("ARGUS_SECRETS_KEY=$(head -c 32 /dev/urandom | base64)" "UI_MODEL_URL=http://127.0.0.1:$((port + 700))")
    flags+=(--set automations.private_hosts=true --set "models.providers=[{name: stand-in, kind: openai, url: 'http://127.0.0.1:$((port + 700))',
      models: [{id: small, stands_for: [fast], input_usd: 0.25, output_usd: 1.25, context_tokens: 200000,
          answer_tokens: 64000, description: 'Quick and cheap, for many short calls', features: [FEATURE_TOOLS]},
        {id: large, stands_for: [strong, judge], input_usd: 5, output_usd: 25},
        {id: medium, input_usd: 3, output_usd: 15}]}]")
  fi
  [ -z "$os" ] || flags+=(--set "search_url=$os?prefix=$db")
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" -c "CREATE DATABASE $db" >"$work/$s.db.log" 2>&1 || {
    echo "cannot create database $db:"
    cat "$work/$s.db.log"
    return 1
  }
  # the suites expect no model: credentials of the environment are not passed to the demo
  env -u ANTHROPIC_API_KEY -u OPENAI_API_KEY "${env_extra[@]}" \
    ARGUS_DATABASE_URL="$(db_url "$db")" "$argus" demo -static "$work/app" --addr "127.0.0.1:$port" "${flags[@]}" ${ARGS[$s]:-} >"$work/$s.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 240)
  do
    curl -sf "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break
    kill -0 "$pid" 2>/dev/null || break
    sleep 1
  done
  mkdir -p "$shots/$s"
  env "${env_extra[@]}" node "tests/ui/$s.js" "http://127.0.0.1:$port" "$shots/$s" >"$work/$s.out" 2>&1
  rc=$?
  kill "$pid" $plugin 2>/dev/null
  wait "$pid" 2>/dev/null
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" >/dev/null 2>&1
  [ -z "$os" ] || curl -s -X DELETE "${os#*+}/$db-*" >/dev/null
  return $rc
}

# One suite with its second try. The first line of its report says how it went.
try() {
  local s=$1 port=$2
  if run_one "$s" "$port"
  then
    echo "PASS $s"
    return
  fi
  cp "$work/$s.out" "$work/$s.first"
  if [ "${UI_RETRIES:-1}" -gt 0 ] && run_one "$s" $((port + 1))
  then
    echo "PASS $s (on a second try with a fresh demo: flaky, the first try is below)"
    grep "^FAIL" "$work/$s.first"
    tail -n 15 "$work/$s.first"
  else
    echo "FAIL $s (log: $work/$s.out, server: $work/$s.log)"
    tail -n 25 "$work/$s.out"
  fi
}

# Tries a suite and shows its report in one piece, for others run beside it.
told() {
  try "$1" "$2" >"$work/$1.report"
  cat "$work/$1.report"
}

# The workbench of the suites is a copy that tells tools/uicover which controls are used.
go build -o "$work/uicover" ./tools/uicover || exit 1
hits=${UI_HITS:-$work/hits}
"$work/uicover" -copy "$work/app" -hits "$hits" -addr "127.0.0.1:$((port - 1))" &
cover=$!
trap 'kill $cover 2>/dev/null' EXIT
until [ -e "$work/app/index.html" ] && curl -s "http://127.0.0.1:$((port - 1))" >/dev/null
do
  kill -0 "$cover" 2>/dev/null || exit 1
  sleep 0.2
done

jobs=${UI_JOBS:-4}
for s in "${suites[@]}"
do
  while [ "$(jobs -rp | wc -l)" -gt "$jobs" ]
  do
    sleep 0.2
  done
  told "$s" "$port" &
  port=$((port + 2))
done
wait $(jobs -p | grep -vx "$cover")
passed=$(cat "$work"/*.report | grep -c ^PASS)
failed=$(( ${#suites[@]} - passed ))
echo "browser suites: $passed of ${#suites[@]} passed"
# only every suite together can use every control, and only when each comes to its end
if [ $# -eq 0 ] && [ "$failed" -eq 0 ]
then
  "$work/uicover" -hits "$hits" || failed=1
fi
exit "$failed"
