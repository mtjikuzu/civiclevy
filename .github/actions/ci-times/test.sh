#!/usr/bin/env bash
# Exercise the report without a live runner or a second Go test run.
set -euo pipefail
export RUNNER_TEMP
RUNNER_TEMP=$(mktemp -d)
trap 'rm -rf "$RUNNER_TEMP"' EXIT
export GITHUB_STEP_SUMMARY="$RUNNER_TEMP/summary.md" GITHUB_SHA=abc123
report="$RUNNER_TEMP/ci-times.json"
cat > "$RUNNER_TEMP/jobs.json" <<'JSON'
{"jobs":[{"steps":[
  {"name":"go test","started_at":"2026-12-26T09:27:51Z","completed_at":"2026-12-26T09:33:18Z","conclusion":"failure"},
  {"name":"Verify coverage","conclusion":"skipped"},
  {"name":"Report timings","status":"in_progress"}
]}]}
JSON
for i in {1..11}; do
  printf 'ok  \texample/pkg%d\t%d.123s\tcoverage: 90%% of statements\n' "$i" "$i"
done > "$RUNNER_TEMP/go-test.log"
printf 'FAIL\texample/failed\t20.5s\nFAIL\n' >> "$RUNNER_TEMP/go-test.log"

bash "$(dirname "$0")/report.sh"
jq -e '
  .commit == "abc123" and
  .steps == [{name:"go test", seconds:327, conclusion:"failure"},
             {name:"Verify coverage", seconds:null, conclusion:"skipped"}] and
  (.slowest_packages | length == 10 and
    .[0] == {package:"example/failed", seconds:20.5} and
    .[9] == {package:"example/pkg3", seconds:3.123})
' "$report" >/dev/null
grep -Fq '| go test | 327 | failure |' "$GITHUB_STEP_SUMMARY"
grep -Fq '| example/failed | 20.5 |' "$GITHUB_STEP_SUMMARY"

# Earlier steps can fail before Go starts.
rm "$RUNNER_TEMP/go-test.log"
bash "$(dirname "$0")/report.sh"
jq -e '.slowest_packages == []' "$report" >/dev/null
