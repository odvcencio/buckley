#!/bin/bash
set -eo pipefail

# Validate the entire request before emitting NUL-delimited arguments.
jq -sje '
  # Legacy args is a string. Parse quotes and escapes without shell expansion.
  def words:
    reduce scan("\\s+|\\x27[^\\x27]*\\x27|\"(?:[^\"\\\\]|\\\\.)*\"|\\\\.|[^\\s\\x27\"\\\\]+|.") as $s ([null];
      if ($s | test("^\\s")) then . + [null]
      elif $s == "\"" or $s == "\u0027" or $s == "\\" then error("incomplete quoting in args")
      elif ($s | startswith("\"")) then .[-1] += ($s[1:-1] | gsub("\\\\(?<c>[\"\\\\$\u0060])"; "\(.c)"))
      elif ($s | startswith("\u0027")) then .[-1] += $s[1:-1]
      elif ($s | startswith("\\")) then .[-1] += $s[1:]
      else .[-1] += $s end) | .[] | select(. != null);
  if length == 1 and (.[0] | type == "object") then .[0] else error("expected one JSON object") end |
  [(if .watch == true then "--watch" else empty end),
   (if .coverage == true then "--coverage" else empty end),
   (.args // "" | words)] as $args |
  ["npm", "test", (if ($args | length) > 0 then "--", $args[] else empty end)] |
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
