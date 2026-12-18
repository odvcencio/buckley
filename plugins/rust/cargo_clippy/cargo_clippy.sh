#!/bin/bash
set -eo pipefail

# Validate the entire request before emitting NUL-delimited arguments.
jq -sje '
  if length == 1 and (.[0] | type == "object") then .[0] else error("expected one JSON object") end |
  ["cargo", "clippy",
   (if .all == true then "--all" elif (.package // "") != "" then "--package=" + .package else empty end),
   (if .fix == true then "--fix" else empty end),
   (if (.deny // [] | length) > 0 then "--", (.deny[] | "-D", .) else empty end)] |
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
