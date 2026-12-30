#!/bin/sh
set -eu
cd "$(dirname "$0")"
thread=$(head -n 1 .state/selected-thread 2>/dev/null || true)
if ! printf '%s\n' "$thread" | grep -Eq '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' || [ "${#thread}" != 36 ]; then
  echo 'Select a session in a one-person WhatsApp group first.'
  exit 1
fi
PATH="$HOME/.local/bin:$PATH"
exec "${CRAB_CODEX:-codex}" resume --remote "unix://${CODEX_HOME:-$HOME/.codex}/app-server-control/app-server-control.sock" "$thread"
