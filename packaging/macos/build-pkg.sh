#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
VERSION="${VERSION:-$(cat "$ROOT_DIR/VERSION")}"
MODE="${1:-dist}"
case "$MODE" in
  dev|build) ARCH="$(go env GOHOSTARCH)" ;;
  dist) ARCH="${ARCH:-universal}" ;;
  *) echo "Usage: build-pkg.sh [dev|build|dist]" >&2; exit 1 ;;
esac
case "${SKIP_NOTARIZE-1}" in
  1|true|yes|on) ;;
  0|false|no|off)
    echo "当前脚本只生成本地签名的应用，尚未集成 Apple 公证。请使用 SKIP_NOTARIZE=1。" >&2
    exit 1 ;;
  *) echo "SKIP_NOTARIZE 只接受布尔值。" >&2; exit 1 ;;
esac
PANEL_TAGS=production
case "${ENABLE_DEVTOOLS:-false}" in
  1|true|yes|on) PANEL_TAGS=production,devtools ;;
  0|false|no|off) ;;
  *) echo "ENABLE_DEVTOOLS 只接受布尔值。" >&2; exit 1 ;;
esac
COMMIT="${COMMIT:-$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo unknown)}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
LDFLAGS="-s -w -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Version=${VERSION} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Commit=${COMMIT} -X github.com/linlay/agent-exec-proxy/internal/buildinfo.BuildTime=${BUILD_TIME}"

STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

source "$ROOT_DIR/packaging/profile.sh"
render() {
  sed -e "s|__VERSION__|$VERSION|g" -e "s|__PRODUCT__|$PRODUCT|g" \
      -e "s|__BUNDLE_ID__|$BUNDLE_ID|g" -e "s|__PROFILE_SUFFIX__|$PROFILE_SUFFIX|g" "$ROOT_DIR/packaging/macos/$1" > "$2"
}
if [[ "$MODE" != dist ]]; then
  # Keep development instances, credentials and workspace grants separate.
  LOCAL_SUFFIX=".local"
  BUNDLE_ID+="$LOCAL_SUFFIX"
  LDFLAGS+=" -X github.com/linlay/agent-exec-proxy/internal/config.localSuffix=$LOCAL_SUFFIX"
  source "$ROOT_DIR/packaging/macos/build-app.sh"
  LOCAL_APP="$ROOT_DIR/build/dev/${DEPLOYMENT:-custom}/$PRODUCT.app"
  mkdir -p "$(dirname "$LOCAL_APP")"
  ditto "$APP" "$LOCAL_APP"
  echo "本机应用 $LOCAL_APP"
  if [[ "$MODE" == dev ]]; then
    "$LOCAL_APP/Contents/MacOS/ExecProxy"
  fi
  exit 0
fi
echo "构建 macOS 安装包 · $VERSION · $ARCH · 跳过 Apple 公证"
mkdir -p "$STAGE/resources"
render resources/login.html "$STAGE/resources/login.html"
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
# Give both slices a local ad-hoc signature. The installer itself remains
# unsigned unless a Developer ID Installer identity is supplied below.
codesign --force --sign - --timestamp=none "$BIN_DST"
codesign --verify --strict --all-architectures "$BIN_DST"

cp -X "$STAGE/proxy.example.json" "$STAGE/root/Library/ZenMind/ExecProxy/configs/proxy.example.json"
render uninstall.sh "$STAGE/root/Library/ZenMind/ExecProxy/uninstall.sh"
chmod 0755 "$STAGE/root/Library/ZenMind/ExecProxy/uninstall.sh"

cp -X "$ROOT_DIR/packaging/macos/postinstall" "$STAGE/scripts/postinstall"
chmod 0755 "$STAGE/scripts/postinstall"

source "$ROOT_DIR/packaging/macos/build-app.sh"
pkgbuild --analyze --root "$STAGE/root" "$STAGE/components.plist"
plutil -replace 0.BundleIsRelocatable -bool false "$STAGE/components.plist"
COMP_PKG="$STAGE/agent-exec-proxy-component.pkg"
pkgbuild \
  --root "$STAGE/root" \
  --component-plist "$STAGE/components.plist" \
  --scripts "$STAGE/scripts" \
  --identifier "com.zenmind.exec-proxy" \
  --version "$VERSION" \
  --install-location "/" \
  "$COMP_PKG"

render distribution.xml.tmpl "$STAGE/distribution.xml"

FINAL_PKG="$OUT_DIR/${PRODUCT}${PROFILE_SUFFIX}-${VERSION}-darwin-${ARCH}.pkg"
if [[ -n "${MACOS_INSTALLER_SIGN_IDENTITY:-}" ]]; then
  productbuild \
    --distribution "$STAGE/distribution.xml" \
    --package-path "$STAGE" \
    --resources "$STAGE/resources" \
    --sign "$MACOS_INSTALLER_SIGN_IDENTITY" \
    "$FINAL_PKG"
else
  productbuild \
    --distribution "$STAGE/distribution.xml" \
    --package-path "$STAGE" \
    --resources "$STAGE/resources" \
    "$FINAL_PKG"
fi

(cd "$OUT_DIR" && shasum -a 256 "${FINAL_PKG##*/}") > "${FINAL_PKG}.sha256"
echo "Built macOS installer: $FINAL_PKG"

if [[ "$ARCH" == "universal" ]]; then
  ZIP_NAME="${PRODUCT}${PROFILE_SUFFIX}-${VERSION}-darwin-universal-portable.zip"
  mkdir "$STAGE/$PRODUCT"
  cp -X "$BIN_DST" "$STAGE/$PRODUCT/agent-exec-proxy"
  render portable.txt "$STAGE/$PRODUCT/README.txt"
  (cd "$STAGE" && zip -X -q "$ZIP_NAME" "$PRODUCT"/{agent-exec-proxy,README.txt})
  mv "$STAGE/$ZIP_NAME" "$OUT_DIR/$ZIP_NAME"
  (cd "$OUT_DIR" && shasum -a 256 "$ZIP_NAME") > "$OUT_DIR/$ZIP_NAME.sha256"
  echo "Built macOS portable archive: $OUT_DIR/$ZIP_NAME"
fi
