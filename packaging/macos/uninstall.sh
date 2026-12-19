#!/usr/bin/env bash
set -euo pipefail

PURGE=false
if [[ "${1:-}" == "--purge" ]]; then
  PURGE=true
fi

echo "Stopping ZenMind Exec Proxy services..."
if command -v agent-exec-proxy >/dev/null 2>&1; then
  agent-exec-proxy service uninstall >/dev/null 2>&1 || true
  agent-exec-proxy service uninstall -system >/dev/null 2>&1 || true
fi

rm -f /usr/local/bin/agent-exec-proxy
rm -rf /Library/ZenMind/ExecProxy

if [[ "$PURGE" == "true" ]]; then
  rm -rf "$HOME/Library/Application Support/ZenMind/ExecProxy"
  rm -rf "$HOME/Library/Logs/ZenMind/ExecProxy"
  rm -rf "/Library/Application Support/ZenMind/ExecProxy"
  rm -rf "/Library/Logs/ZenMind/ExecProxy"
  echo "Removed ZenMind Exec Proxy and all local state."
else
  echo "Removed ZenMind Exec Proxy binaries (user config/state preserved; pass --purge to remove)."
fi
