#!/usr/bin/env bash
# Build, package, smoke-test, and upload a mailcrate release to the deploy host.
# Usage: deploy/dev.sh [--dry-run] [--skip-smoke] [--skip-upload]
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

DEPLOY_USER="${DEPLOY_USER:-}"
DEPLOY_HOST="${DEPLOY_HOST:-}"
DEPLOY_PORT="${DEPLOY_PORT:-22}"
DEPLOY_STAGE="${DEPLOY_STAGE:-mailcrate/stage}"
SMOKE_HTTP_PORT="${SMOKE_HTTP_PORT:-18080}"
SMOKE_SMTP_PORT="${SMOKE_SMTP_PORT:-12525}"
SMOKE_IMAP_PORT="${SMOKE_IMAP_PORT:-11143}"
REDIS_URL="${REDIS_URL:-redis://127.0.0.1:6379}"

DRY_RUN=0
SKIP_SMOKE=0
SKIP_UPLOAD=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    --skip-smoke) SKIP_SMOKE=1 ;;
    --skip-upload) SKIP_UPLOAD=1 ;;
    *) echo "unknown argument: $arg" >&2; exit 2 ;;
  esac
done

run() {
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "[dry-run] $*"
  else
    echo "[run] $*"
    "$@"
  fi
}

require_var() { # name value
  if [[ -z "${2:-}" ]]; then
    echo "missing required variable: $1 (export it or set in .env)" >&2
    exit 2
  fi
}

echo "deploy dev.sh: dry_run=$DRY_RUN skip_smoke=$SKIP_SMOKE skip_upload=$SKIP_UPLOAD"

# 1. Build
run make -C "$ROOT" build

VER="$(date +%F)-$(cd "$ROOT" && git rev-parse --short HEAD)"
PKG="$ROOT/build/release/$VER"

# 2. Package with a fixed layout
if [[ $DRY_RUN -eq 0 ]]; then
  rm -rf "$PKG"
  mkdir -p "$PKG/web"
  cp "$ROOT/build/mailcrate" "$PKG/mailcrate"
  cp -r "$ROOT/web/dist" "$PKG/web/dist"
  cp "$ROOT/deploy/prod.sh" "$PKG/prod.sh"
  chmod +x "$PKG/prod.sh"
fi
echo "packaged: $PKG"
test -f "$PKG/mailcrate"
test -f "$PKG/web/dist/index.html"
test -f "$PKG/prod.sh"
