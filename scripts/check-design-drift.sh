#!/usr/bin/env bash
# Fails if the market-brief export palette (internal/features/marketbrief/export/palette.go)
# differs from the DS 2.0 design tokens, norviq-web-v2/design/tokens.json. The PDF and PNG
# exports draw with palette.go; the web and iOS generate their colours from tokens.json.
#
#   ./scripts/check-design-drift.sh
#
# Canonical source, in order:
#   1. $DESIGN_WEB_DIR (a norviq-web-v2 checkout), or ../norviq-web-v2 / ../../norviq-web-v2
#      when it has design/tokens.json (local runs from the main checkout or a worktree);
#   2. otherwise norviq-web-v2 main through `gh api` (CI; the repo is public, GH_TOKEN is the
#      workflow token).
# The field-to-token mapping and the comparison live in TestPaletteAgainstTokens.
# Fix: change palette.go to the token's values (light = $value, dark =
# $extensions.norviq.dark), after the web change has merged.
set -euo pipefail

cd "$(dirname "$0")/.."

WEB_REPO="FinancePlanner/norviq-web-v2"
TOKENS="design/tokens.json"

web_dir="${DESIGN_WEB_DIR:-}"
if [ -z "$web_dir" ]; then
  for d in ../norviq-web-v2 ../../norviq-web-v2; do
    if [ -s "$d/$TOKENS" ]; then
      web_dir="$d"
      break
    fi
  done
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

if [ -n "$web_dir" ]; then
  tokens="$web_dir/$TOKENS"
  where="$tokens"
else
  tokens="$tmp/tokens.json"
  where="$WEB_REPO@main:$TOKENS"
  if ! gh api "repos/$WEB_REPO/contents/$TOKENS?ref=main" -H "Accept: application/vnd.github.raw" \
    >"$tokens" 2>"$tmp/gh.err"; then
    echo "::error::Could not fetch $where: $(cat "$tmp/gh.err")" >&2
    exit 1
  fi
fi
if [ ! -s "$tokens" ]; then
  echo "::error::$where is missing or empty." >&2
  exit 1
fi

echo "palette.go vs $where"
DESIGN_TOKENS_JSON="$(cd "$(dirname "$tokens")" && pwd)/$(basename "$tokens")" \
  go test -count=1 -run '^TestPaletteAgainstTokens$' -v ./internal/features/marketbrief/export/
