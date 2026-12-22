#!/bin/sh
set -eu

if ! id -u agent-exec-proxy >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /var/lib/agent-exec-proxy --no-create-home --shell /usr/sbin/nologin agent-exec-proxy
fi
install -d -o agent-exec-proxy -m 0700 /etc/agent-exec-proxy /var/lib/agent-exec-proxy

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi
exit 0
