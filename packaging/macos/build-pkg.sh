#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
VERSION="${VERSION:-$(cat "$ROOT_DIR/VERSION")}"
ARCH="${ARCH:-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')}"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/dist/packages}"
COMMIT="${COMMIT:-$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo unknown)}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
LDFLAGS="-s -w -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Version=${VERSION} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Commit=${COMMIT} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.BuildTime=${BUILD_TIME}"

STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

mkdir -p "$OUT_DIR"
mkdir -p "$STAGE/root/Library/ZenMind/ExecProxy/bin"
mkdir -p "$STAGE/root/Library/ZenMind/ExecProxy/configs"
mkdir -p "$STAGE/scripts"

BIN_DST="$STAGE/root/Library/ZenMind/ExecProxy/bin/agent-exec-proxy"
if [[ "$ARCH" == "universal" ]]; then
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go -C "$ROOT_DIR" build -trimpath -ldflags "$LDFLAGS" -o "$STAGE/bin-arm64" ./cmd/agent-exec-proxy
  CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go -C "$ROOT_DIR" build -trimpath -ldflags "$LDFLAGS" -o "$STAGE/bin-amd64" ./cmd/agent-exec-proxy
  lipo -create -output "$BIN_DST" "$STAGE/bin-arm64" "$STAGE/bin-amd64"
else
  CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go -C "$ROOT_DIR" build -trimpath -ldflags "$LDFLAGS" -o "$BIN_DST" ./cmd/agent-exec-proxy
fi
chmod 0755 "$BIN_DST"

cp "$ROOT_DIR/configs/proxy.example.json" "$STAGE/root/Library/ZenMind/ExecProxy/configs/proxy.example.json"
cp "$ROOT_DIR/packaging/macos/uninstall.sh" "$STAGE/root/Library/ZenMind/ExecProxy/uninstall.sh"
chmod 0755 "$STAGE/root/Library/ZenMind/ExecProxy/uninstall.sh"

cp "$ROOT_DIR/packaging/macos/postinstall" "$STAGE/scripts/postinstall"
chmod 0755 "$STAGE/scripts/postinstall"

COMP_PKG="$STAGE/agent-exec-proxy-component.pkg"
pkgbuild \
  --root "$STAGE/root" \
  --scripts "$STAGE/scripts" \
  --identifier "com.zenmind.exec-proxy" \
  --version "$VERSION" \
  --install-location "/" \
  "$COMP_PKG"

sed "s/__VERSION__/${VERSION}/g" "$ROOT_DIR/packaging/macos/distribution.xml.tmpl" > "$STAGE/distribution.xml"

FINAL_PKG="$OUT_DIR/agent-exec-proxy-${VERSION}-darwin-${ARCH}.pkg"
if [[ -n "${MACOS_INSTALLER_SIGN_IDENTITY:-}" ]]; then
  productbuild \
    --distribution "$STAGE/distribution.xml" \
    --package-path "$STAGE" \
    --sign "$MACOS_INSTALLER_SIGN_IDENTITY" \
    "$FINAL_PKG"
else
  productbuild \
    --distribution "$STAGE/distribution.xml" \
    --package-path "$STAGE" \
    "$FINAL_PKG"
fi

shasum -a 256 "$FINAL_PKG" > "${FINAL_PKG}.sha256"
echo "Built macOS installer: $FINAL_PKG"
