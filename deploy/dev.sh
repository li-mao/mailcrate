#!/usr/bin/env bash
# Build, package, smoke-test, and upload a mailcrate release to the deploy host.
# Usage: deploy/dev.sh [--dry-run] [--skip-smoke] [--skip-upload]
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

DEPLOY_USER="${DEPLOY_USER:-}"
DEPLOY_HOST="${DEPLOY_HOST:-}"
DEPLOY_PORT="${DEPLOY_PORT:-22}"
DEPLOY_STAGE="${DEPLOY_STAGE:-mailcrate/stage}"
SSH_OPTS="${SSH_OPTS:-}"
SMOKE_HTTP_PORT="${SMOKE_HTTP_PORT:-18080}"
SMOKE_SMTP_PORT="${SMOKE_SMTP_PORT:-12525}"
SMOKE_IMAP_PORT="${SMOKE_IMAP_PORT:-11143}"
REDIS_URL="${REDIS_URL:-redis://127.0.0.1:6379}"
SSH_TARGET=""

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
if [[ $DRY_RUN -eq 0 ]]; then
  test -f "$PKG/mailcrate"
  test -f "$PKG/web/dist/index.html"
  test -f "$PKG/prod.sh"
fi

# 3. Local smoke test
if [[ $SKIP_SMOKE -eq 1 ]]; then
  echo "skipping local smoke test"
elif [[ $DRY_RUN -eq 1 ]]; then
  echo "[dry-run] local smoke test would run (health + web 200)"
else
  if ! redis-cli -u "$REDIS_URL" ping >/dev/null 2>&1; then
    echo "local Redis unreachable at $REDIS_URL (start it or pass --skip-smoke)" >&2
    exit 1
  fi
  SMOKE_DIR="$(mktemp -d)"
  SMOKE_PID=""
  cleanup() { [[ -n "$SMOKE_PID" ]] && kill "$SMOKE_PID" 2>/dev/null || true; rm -rf "$SMOKE_DIR"; }
  trap cleanup EXIT
  if [[ $DRY_RUN -eq 0 ]]; then
    env \
      APP_ENV=development \
      HTTP_ADDR="127.0.0.1:$SMOKE_HTTP_PORT" \
      SMTP_ADDR="127.0.0.1:$SMOKE_SMTP_PORT" \
      IMAP_ADDR="127.0.0.1:$SMOKE_IMAP_PORT" \
      PUBLIC_ORIGIN="http://127.0.0.1:$SMOKE_HTTP_PORT" \
      WEB_DIST_DIR="$PKG/web/dist" \
      TURSO_URL="file:$SMOKE_DIR/smoke.db" \
      REDIS_URL="$REDIS_URL" \
      SESSION_SECRET="$(openssl rand -hex 32)" \
      ACTIVATION_CODE_PEPPER="$(openssl rand -hex 32)" \
      MAIL_DOMAIN="smoke.test" \
      SMTP_HOSTNAME="localhost" \
      IMAP_HOSTNAME="localhost" \
      BOOTSTRAP_ADMIN_USERNAME="smoke-admin" \
      BOOTSTRAP_ADMIN_PASSWORD="smoke-admin-pass" \
      BOOTSTRAP_USER_1_USERNAME="smoke-user1" \
      BOOTSTRAP_USER_1_PASSWORD="smoke-pass-1" \
      BOOTSTRAP_USER_2_USERNAME="smoke-user2" \
      BOOTSTRAP_USER_2_PASSWORD="smoke-pass-2" \
      BOOTSTRAP_USER_3_USERNAME="smoke-user3" \
      BOOTSTRAP_USER_3_PASSWORD="smoke-pass-3" \
      "$PKG/mailcrate" >"$SMOKE_DIR/server.log" 2>&1 &
    SMOKE_PID=$!
  fi
  ok=0
  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:$SMOKE_HTTP_PORT/health/ready" 2>/dev/null | grep -q '"status":"ok"'; then
      ok=1
      break
    fi
    sleep 1
  done
  if [[ $ok -eq 1 ]]; then
    code="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:$SMOKE_HTTP_PORT/" 2>/dev/null)"
    if [[ "$code" != "200" ]]; then
      echo "smoke failed: web bundle returned $code" >&2
      exit 1
    fi
    echo "smoke passed (health ok, web 200)"
  else
    echo "smoke failed: server did not become healthy" >&2
    [[ -f "$SMOKE_DIR/server.log" ]] && tail -20 "$SMOKE_DIR/server.log" >&2 || true
    exit 1
  fi
fi

# 4. Upload
if [[ $SKIP_UPLOAD -eq 1 ]]; then
  echo "skipping upload (--skip-upload)"
else
  require_var DEPLOY_USER "$DEPLOY_USER"
  require_var DEPLOY_HOST "$DEPLOY_HOST"
  SSH_TARGET="$DEPLOY_USER@$DEPLOY_HOST"
  run ssh $SSH_OPTS -p "$DEPLOY_PORT" "$SSH_TARGET" "mkdir -p ~/$DEPLOY_STAGE/$VER"
  remote_rsync=0
  if command -v rsync >/dev/null 2>&1 && [[ $DRY_RUN -eq 0 ]] \
    && ssh $SSH_OPTS -p "$DEPLOY_PORT" "$SSH_TARGET" 'command -v rsync >/dev/null 2>&1' 2>/dev/null; then
    remote_rsync=1
  elif command -v rsync >/dev/null 2>&1 && [[ $DRY_RUN -eq 1 ]]; then
    remote_rsync=1
  fi
  if [[ $remote_rsync -eq 1 ]]; then
    run rsync -az -e "ssh $SSH_OPTS -p $DEPLOY_PORT" "$PKG/" "$SSH_TARGET:~/$DEPLOY_STAGE/$VER/"
  else
    run scp $SSH_OPTS -C -P "$DEPLOY_PORT" -r "$PKG/mailcrate" "$PKG/web" "$PKG/prod.sh" "$SSH_TARGET:~/$DEPLOY_STAGE/$VER/"
    echo "note: rsync unavailable on the remote host; fell back to scp" >&2
  fi
fi

echo
echo "=== next step on the server ==="
if [[ -n "$SSH_TARGET" ]]; then
  echo "ssh $SSH_OPTS -p $DEPLOY_PORT $SSH_TARGET"
fi
echo "sudo bash ~/$DEPLOY_STAGE/$VER/prod.sh"
