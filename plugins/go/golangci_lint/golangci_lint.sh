#!/bin/bash
set -eo pipefail

# Validate the entire request before emitting NUL-delimited arguments.
jq -sje '
  if length == 1 and (.[0] | type == "object") then .[0] else error("expected one JSON object") end |
  (.enable // [] | join(",")) as $enable |
  (.disable // [] | join(",")) as $disable |
  ["golangci-lint", "run",
   (if $enable != "" then "--enable=" + $enable else empty end),
   (if $disable != "" then "--disable=" + $disable else empty end),
   (if .fix == true then "--fix" else empty end),
   (.path // "./...")] |
  if all(.[]; type == "string" and index("\u0000") == null)
  then .[] | ., "\u0000" else error("invalid command argument") end
' | {
    cmd=()
    while IFS= read -r -d '' arg; do cmd+=("$arg"); done
    (( ${#cmd[@]} )) || exit 1
    status=0
    output=$("${cmd[@]}" 2>&1) || status=$?
    printf '%s\n' "$output" | jq -Rs --argjson code "$status" \
        '{success: ($code == 0), data: {output: ., exit_code: $code}}'
    exit "$status"
}
