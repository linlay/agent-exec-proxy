#!/usr/bin/env bash
set -euo pipefail

# Builds a standards-compliant Debian .deb package using only POSIX ar/tar/gzip
# so Linux packages can be built natively on macOS or Linux without dpkg/nfpm.

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
VERSION="${VERSION:-$(cat "$ROOT_DIR/VERSION")}"
ARCH="${ARCH:-amd64}"
COMMIT="${COMMIT:-$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo unknown)}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
LDFLAGS="-s -w -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Version=${VERSION} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Commit=${COMMIT} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.BuildTime=${BUILD_TIME}"

STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

source "$ROOT_DIR/packaging/profile.sh"
mkdir -p "$STAGE/data/usr/bin"
mkdir -p "$STAGE/data/etc/agent-exec-proxy"
mkdir -p "$STAGE/data/lib/systemd/system"
mkdir -p "$STAGE/data/usr/lib/systemd/user"
mkdir -p "$STAGE/control"

CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go -C "$ROOT_DIR" build -trimpath -ldflags "$LDFLAGS" \
  -o "$STAGE/data/usr/bin/agent-exec-proxy" ./cmd/agent-exec-proxy
chmod 0755 "$STAGE/data/usr/bin/agent-exec-proxy"

cp "$STAGE/proxy.example.json" "$STAGE/data/etc/agent-exec-proxy/proxy.example.json"
sed "s/^Description=.*/Description=$PRODUCT/" "$ROOT_DIR/packaging/linux/agent-exec-proxy.service" > "$STAGE/data/lib/systemd/system/agent-exec-proxy.service"
sed "s/^Description=.*/Description=$PRODUCT/" "$ROOT_DIR/packaging/linux/agent-exec-proxy-user.service" > "$STAGE/data/usr/lib/systemd/user/agent-exec-proxy.service"
chmod 0644 "$STAGE/data/etc/agent-exec-proxy/proxy.example.json" \
  "$STAGE/data/lib/systemd/system/agent-exec-proxy.service" \
  "$STAGE/data/usr/lib/systemd/user/agent-exec-proxy.service"

INSTALLED_KB="$(du -sk "$STAGE/data" | awk '{print $1}')"
cat > "$STAGE/control/control" <<EOF
Package: agent-exec-proxy
Version: ${VERSION}
Section: utils
Priority: optional
Architecture: ${ARCH}
Installed-Size: ${INSTALLED_KB}
Maintainer: ZenMind <support@zenmind.cc>
Description: ${PRODUCT}
 Outbound-only Device Link agent supporting Native OIDC headless login,
 bounded workspace reads/writes, persistent receipts, and controlled shell execution.
EOF

cp "$ROOT_DIR/packaging/linux/postinstall.sh" "$STAGE/control/postinst"
cp "$ROOT_DIR/packaging/linux/preremove.sh" "$STAGE/control/prerm"
chmod 0755 "$STAGE/control/postinst" "$STAGE/control/prerm"

printf '2.0\n' > "$STAGE/debian-binary"
# dpkg rejects PAX extended headers, including macOS file attributes.
for part in control data; do
  COPYFILE_DISABLE=1 tar --format=ustar --owner=0 --group=0 -C "$STAGE/$part" -czf "$STAGE/$part.tar.gz" .
done

OUT_DEB="$OUT_DIR/${PRODUCT}${PROFILE_SUFFIX}_${VERSION}_linux_${ARCH}.deb"
rm -f "$OUT_DEB"
(
  cd "$STAGE"
  ar rcS "$OUT_DEB" debian-binary control.tar.gz data.tar.gz
)

if command -v shasum >/dev/null 2>&1; then
  (cd "$OUT_DIR" && shasum -a 256 "${OUT_DEB##*/}") > "${OUT_DEB}.sha256"
elif command -v sha256sum >/dev/null 2>&1; then
  (cd "$OUT_DIR" && sha256sum "${OUT_DEB##*/}") > "${OUT_DEB}.sha256"
fi
echo "Built Debian package: $OUT_DEB"
