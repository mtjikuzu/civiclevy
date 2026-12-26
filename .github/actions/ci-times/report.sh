#!/usr/bin/env bash
set -euo pipefail

report="$RUNNER_TEMP/ci-times.json"
# The log is absent if a check failed before the suite ran.
touch "$RUNNER_TEMP/go-test.log"
jq -e --arg commit "$GITHUB_SHA" --rawfile log "$RUNNER_TEMP/go-test.log" '
  {
    commit: $commit,
    steps: [.jobs[0].steps[] | select(.conclusion != null) | {
      name, conclusion,
      seconds: (if .conclusion == "skipped" then null
                else (.completed_at | fromdateiso8601) - (.started_at | fromdateiso8601) end)
    }],
    slowest_packages: ([
      $log | split("\n")[] |
      capture("^(?:ok +|FAIL)\t(?<package>[^\t]+)\t(?<seconds>[0-9.]+)s(\t|$)") |
      .seconds |= tonumber
    ] | sort_by(-.seconds, .package) | .[:10])
  }
' "$RUNNER_TEMP/jobs.json" > "$report"

jq -r '
  "## CI timings", "",
  "| Step | Wall seconds | Result |", "| --- | ---: | --- |",
  (.steps[] | "| \(.name) | \(.seconds // "n/a") | \(.conclusion) |"),
  "", "### Ten slowest Go packages", "",
  "| Package | Seconds |", "| --- | ---: |",
  (.slowest_packages[] | "| \(.package) | \(.seconds) |")
' "$report" >> "$GITHUB_STEP_SUMMARY"
