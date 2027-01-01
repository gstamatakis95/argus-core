#!/usr/bin/env bash
# Run the workbench browser suites (tests/ui/*.js), each against a fresh `argus demo` (the Go service) on a
# Postgres database of its own, created for the run and dropped after it.
#
#   tools/ui-suites.sh                                                                  # every suite, in memory
#   tools/ui-suites.sh --db memory:// smoke ask                                         # some of them
#   tools/ui-suites.sh --db postgres://argus:argus@localhost:5432/postgres?sslmode=disable
#
#   --db URL      a database to connect to with psql and create others from, with the extension pgvector (make db has
#                 it). Each suite's database has the same URL with another name (memory://)
#   --argus FILE  a built binary, instead of building ./cmd/argus
#   --jobs N      suites that run side by side (4)
#   --retries N   second tries of a suite that failed, 0 or 1 (1)
#   --shots DIR   where screenshots go, a folder for each suite (/tmp/ui-shots)
#   --port N      the first port (8790)
#   --hits FILE   where the controls that were used are noted
#   --settle MS   how long the suite smoke waits after a write (600)
#   --seed N, --steps N   the walk of the suite all-combined
#
# After every suite has passed, tools/uicover lists the
# controls that none of them used, and the run fails when there are any. Needs Go, psql, Node 18+ and Playwright
# (NODE_PATH pointing at a node_modules with `playwright`). Exit code: the number of failed suites.
set -u
cd "$(dirname "$0")/.."
# What a suite needs beside the plain demo.
declare -A ARGS=(
  [alerts]="--domain temporal" [all-alerts]="--domain temporal" [all-links]="--domain temporal --backdate"
  [all-time]="--domain temporal --backdate" [ask]="--domain temporal --backdate" [knowledge]="--domain knowledge"
  [learning]="--domain insurance_claims" [temporal]="--domain temporal" [timeline]="--domain temporal"
)
base=memory:// argus='' jobs=4 retries=1 shots=/tmp/ui-shots port=8790 hits='' settle='' seed='' steps=''
while [[ ${1:-} == --* ]]
do
  case $1 in
    --db) base=$2 ;;
    --argus) argus=$2 ;;
    --jobs | --retries | --shots | --port | --hits | --settle | --seed | --steps) printf -v "${1#--}" %s "$2" ;;
    *)
      echo "$1 is no option, see the top of $0" >&2
      exit 1
      ;;
  esac
  shift 2
done
suites=("$@")
[ ${#suites[@]} -eq 0 ] && mapfile -t suites < <(basename -s .js tests/ui/*.js)
work=$(mktemp -d)
export NODE_PATH=${NODE_PATH:-/opt/node-tools/node_modules}
export NO_PROXY=${NO_PROXY:-localhost,127.0.0.1}
if [ -z "$argus" ]
then
  argus=$work/argus
  go build -o "$argus" ./cmd/argus || {
    echo "cannot build ./cmd/argus" >&2
    exit 1
  }
fi
# The URL of another database on the same server.
db_url() {
  echo "$base" | sed -E "s#^([a-z]+://[^/?]*)(/[^?]*)?#\1/$1#"
}
# One suite against a fresh demo database on its own port. Returns the suite's exit code.
run_one() {
  local s=$1 port=$2 db="ui_${1//-/_}_$2_$$" words=() flags=(--set "secrets_key_file=$work/$1.key") pid rc plugin=
  [ "$s" = team ] && flags+=(--alerts=false)
  # the suites count what is there, so only those about the sample get it like a new user does
  case $s in samples | all-pipeline | all-presets) ;; *) flags+=(--set no_sample=true) ;; esac
  # nobody signs in and the tests act as people of the demo's team, but for the suites about signing in
  case $s in signin | all-signin | password) ;; *) flags+=(--team --set sign_in.open=true) ;; esac
  # a rule calls a web hook on this machine
  [[ $s == *automations ]] && flags+=(--set automations.private_hosts=true)
  # people sign in with a provider in another process
  if [[ $s == *signin ]]
  then
    node tests/ui/plugins/identity.js $((port + 500)) >"$work/$s.plugin.log" 2>&1 &
    plugin=$!
    sleep 1
    flags+=(--set "sign_in.plugins=[http://127.0.0.1:$((port + 500))]" --set 'sign_in.owners=[ann@example.org]' --set 'sign_in.creators=[dana@example.org]')
  fi
  # a stand-in for a language model, which answers as one of three
  if [[ $s == all-clusterlabels || $s == all-models ]]
  then
    node tests/ui/plugins/model.js $((port + 700)) >"$work/$s.plugin.log" 2>&1 &
    plugin=$!
    # the stand-in is on this machine
    words=("http://127.0.0.1:$((port + 700))")
    flags+=(--set automations.private_hosts=true --set "models.providers=[{name: stand-in, kind: openai, url: 'http://127.0.0.1:$((port + 700))',
      models: [{id: small, stands_for: [fast], input_usd: 0.25, output_usd: 1.25, context_tokens: 200000,
          answer_tokens: 64000, description: 'Quick and cheap, for many short calls', features: [FEATURE_TOOLS]},
        {id: large, stands_for: [strong, judge], input_usd: 5, output_usd: 25},
        {id: medium, input_usd: 3, output_usd: 15}]}]")
  fi
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" -c "CREATE DATABASE $db" >"$work/$s.db.log" 2>&1 || {
    echo "cannot create database $db:"
    cat "$work/$s.db.log"
    return 1
  }
  case $s in
    smoke) words=("$settle") ;;
    all-combined) words=("$seed" "$steps") ;;
    all-trouble) echo damaged >"$work/$s.key" ;;
  esac
  ARGUS_DATABASE_URL="$(db_url "$db")" "$argus" demo -static "$work/app" --addr "127.0.0.1:$port" "${flags[@]}" ${ARGS[$s]:-} >"$work/$s.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 240)
  do
    curl -sf "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break
    kill -0 "$pid" 2>/dev/null || break
    sleep 1
  done
  mkdir -p "$shots/$s"
  node "tests/ui/$s.js" "http://127.0.0.1:$port" "$shots/$s" "${words[@]}" >"$work/$s.out" 2>&1
  rc=$?
  kill "$pid" $plugin 2>/dev/null
  wait "$pid" 2>/dev/null
  [[ $base == memory:* ]] || psql "$base" -qc "DROP DATABASE IF EXISTS $db" >/dev/null 2>&1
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
  if [ "$retries" -gt 0 ] && run_one "$s" $((port + 1))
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
hits=${hits:-$work/hits}
"$work/uicover" -copy "$work/app" -hits "$hits" -addr "127.0.0.1:$((port - 1))" &
cover=$!
trap 'kill $cover 2>/dev/null' EXIT
until [ -e "$work/app/index.html" ] && curl -s "http://127.0.0.1:$((port - 1))" >/dev/null
do
  kill -0 "$cover" 2>/dev/null || exit 1
  sleep 0.2
done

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
