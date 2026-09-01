#!/usr/bin/env bash
set -euo pipefail

repo_root="${1:-}"
if [[ -z "$repo_root" ]]; then
  repo_root="$(git rev-parse --show-toplevel 2>/dev/null || true)"
fi

if [[ -z "$repo_root" || ! -d "$repo_root/.git" ]]; then
  printf '[FAIL] repository root is missing or is not a Git worktree\n' >&2
  exit 2
fi

failures=0

pass() {
  printf '[PASS] %s\n' "$1"
}

fail() {
  printf '[FAIL] %s\n' "$1" >&2
  failures=$((failures + 1))
}

require_pattern() {
  local label="$1"
  local pattern="$2"
  local path="$3"

  if [[ ! -f "$repo_root/$path" ]]; then
    fail "$label: missing $path"
    return
  fi

  if rg -q -- "$pattern" "$repo_root/$path"; then
    pass "$label"
  else
    fail "$label: pattern not found in $path"
  fi
}

require_file() {
  local label="$1"
  local path="$2"

  if [[ -f "$repo_root/$path" ]]; then
    pass "$label"
  else
    fail "$label: missing $path"
  fi
}

require_pattern \
  'EasyPay order query uses GET helper' \
  'body, statusCode, err := e\.getRaw\(ctx, e\.apiBase\(\)\+"/api\.php", params\)' \
  'backend/internal/payment/provider/easypay.go'

require_pattern \
  'EasyPay GET helper strips URL-bearing transport errors' \
  'if urlErr, ok := err\.\(\*url\.Error\); ok && urlErr\.Err != nil' \
  'backend/internal/payment/provider/easypay.go'

require_pattern \
  'EasyPay provider transport redaction test exists' \
  'TestEasyPayQueryOrderTransportErrorDoesNotLeakCredential' \
  'backend/internal/payment/provider/easypay_query_test.go'

require_pattern \
  'EasyPay service draft test requires GET' \
  'require\.Equal\(t, http\.MethodGet, r\.Method\)' \
  'backend/internal/service/payment_config_providers_test.go'

require_pattern \
  'Docker frontend build heap remains 4096 MiB' \
  'ENV NODE_OPTIONS=--max-old-space-size=4096' \
  'deploy/Dockerfile'

require_pattern \
  'Standalone docs site is excluded from the main image context' \
  '^website-docs/$' \
  '.dockerignore'

require_file 'Standalone documentation site package exists' 'website-docs/package.json'
require_file 'Standalone documentation site config exists' 'website-docs/.vitepress/config.mts'

version_file="$repo_root/backend/cmd/server/VERSION"
if [[ -f "$version_file" ]] && rg -q '^[0-9]+\.[0-9]+\.[0-9]+$' "$version_file"; then
  pass "Application VERSION is semantic: $(tr -d '\r\n' < "$version_file")"
else
  fail 'Application VERSION is missing or is not MAJOR.MINOR.PATCH'
fi

if git -C "$repo_root" diff --check --quiet; then
  pass 'Git diff has no whitespace errors'
else
  fail 'Git diff contains whitespace errors'
fi

if (( failures > 0 )); then
  printf '[RESULT] %d customization check(s) failed\n' "$failures" >&2
  exit 1
fi

printf '[RESULT] customization contract preserved\n'
