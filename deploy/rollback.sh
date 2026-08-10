#!/usr/bin/env bash
# Switch /opt/mailcrate/current to a previous release and restart the service.
set -euo pipefail

ROOT="${MAILCRATE_ROOT:-/opt/mailcrate}"
SERVICE="${MAILCRATE_SERVICE:-mailcrate}"
RELEASES="$ROOT/releases"
CURRENT="$ROOT/current"

usage() {
  echo "usage: $0 --list | <release-dir>"
  echo "  --list              list available releases (newest first)"
  echo "  <release-dir>       e.g. 2026-08-09-0e28f9b"
  exit 2
}

if [[ "${1:-}" == "--list" ]]; then
  ls -1t "$RELEASES" 2>/dev/null || { echo "no releases directory: $RELEASES" >&2; exit 1; }
  exit 0
fi

[[ $# -eq 1 ]] || usage

TARGET="$RELEASES/$1"
if [[ ! -d "$TARGET" ]]; then
  echo "release not found: $1 (see: $0 --list)" >&2
  exit 1
fi
if [[ ! -f "$TARGET/mailcrate" ]]; then
  echo "release missing binary: $TARGET/mailcrate" >&2
  exit 1
fi

ln -sfn "$TARGET" "$CURRENT"
echo "current -> $TARGET"

if systemctl restart "$SERVICE" 2>/dev/null; then
  echo "service $SERVICE restarted with release $1"
else
  echo "switched symlink; restart the service manually with: sudo systemctl restart $SERVICE" >&2
fi
