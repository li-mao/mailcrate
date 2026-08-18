#!/usr/bin/env bash
# Install a staged mailcrate release, switch the symlink, restart, health-check,
# and roll back automatically on failure. Run with sudo on the deploy host.
set -euo pipefail

MAILCRATE_ROOT="${MAILCRATE_ROOT:-/opt/mailcrate}"
SERVICE="${SERVICE:-mailcrate}"
RESTART_CMD="${RESTART_CMD:-systemctl restart $SERVICE}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:8080/health/ready}"
WEB_URL="${WEB_URL:-http://127.0.0.1:8080/}"
HEALTH_RETRIES="${HEALTH_RETRIES:-15}"

STAGED="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VER="$(basename "$STAGED")"
RELEASES="$MAILCRATE_ROOT/releases"
CURRENT="$MAILCRATE_ROOT/current"

fail() { echo "error: $*" >&2; exit 1; }

[[ -f "$STAGED/mailcrate" ]] || fail "missing $STAGED/mailcrate"
file "$STAGED/mailcrate" | grep -q ELF || fail "$STAGED/mailcrate is not an ELF executable"
[[ -f "$STAGED/web/dist/index.html" ]] || fail "missing $STAGED/web/dist/index.html"
[[ -n "$VER" && "$VER" != "." && "$VER" != "/" ]] || fail "cannot determine release version from $STAGED"

PREV="$(readlink "$CURRENT" 2>/dev/null || true)"
TARGET="$RELEASES/$VER"
if [[ -e "$TARGET" && "$(readlink -f "$CURRENT")" != "$(readlink -f "$TARGET")" && "$PREV" != "$VER" ]]; then
  rm -rf "$TARGET"
fi
install -d "$TARGET"
cp -a "$STAGED/." "$TARGET/"
if [[ "$(id -u)" -eq 0 ]]; then
  chown -R root:mailcrate "$TARGET"
fi

ln -sfn "$TARGET" "$CURRENT"
echo "current -> $TARGET"
eval "$RESTART_CMD"

healthy=0
for _ in $(seq 1 "$HEALTH_RETRIES"); do
  if curl -fsS "$HEALTH_URL" | grep -q '"status":"ok"' && curl -fsS -o /dev/null "$WEB_URL"; then
    healthy=1
    break
  fi
  sleep 1
done

if [[ $healthy -eq 1 ]]; then
  echo "deployed $VER (previous release kept at $PREV)"
  exit 0
fi

echo "health check failed; rolling back to $PREV" >&2
if [[ -n "$PREV" && -d "$PREV" ]]; then
  ln -sfn "$PREV" "$CURRENT"
  if ! eval "$RESTART_CMD"; then
    echo "rollback restart failed; run manually: sudo deploy/rollback.sh $(basename "$PREV")" >&2
  fi
  echo "rolled back to $PREV" >&2
else
  echo "no previous release to roll back to; current points to $CURRENT" >&2
fi
exit 1
