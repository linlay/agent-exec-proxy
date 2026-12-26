#!/usr/bin/env bash
set -euo pipefail

PURGE=false
if [[ "${1:-}" == "--purge" ]]; then
  PURGE=true
fi

echo "Stopping __PRODUCT__ services..."
if command -v agent-exec-proxy >/dev/null 2>&1; then
  agent-exec-proxy service uninstall >/dev/null 2>&1 || true
  agent-exec-proxy service uninstall -system >/dev/null 2>&1 || true
fi

app="/Applications/__PRODUCT__.app"
if [[ -d "$app" && ! -L "$app" && "$(plutil -extract CFBundleIdentifier raw "$app/Contents/Info.plist")" == "__BUNDLE_ID__" ]]; then
  rm -rf "$app"
fi
rm -f /usr/local/bin/agent-exec-proxy
rm -rf /Library/ZenMind/ExecProxy

if [[ "$PURGE" == "true" ]]; then
  rm -rf "$HOME/Library/Application Support/ZenMind/ExecProxy__PROFILE_SUFFIX__"
  rm -rf "$HOME/Library/Logs/ZenMind/ExecProxy__PROFILE_SUFFIX__"
  rm -rf "/Library/Application Support/ZenMind/ExecProxy"
  rm -rf "/Library/Logs/ZenMind/ExecProxy"
  echo "Removed __PRODUCT__ and all local state."
else
  echo "Removed __PRODUCT__ binaries (user config/state preserved; pass --purge to remove)."
fi
