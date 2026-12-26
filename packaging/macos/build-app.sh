#!/usr/bin/env bash
# Sourced by build-pkg.sh so the CLI and the panel always share a profile.
APP="$STAGE/root/Applications/$PRODUCT.app"
FRONTEND="$ROOT_DIR/desktop/frontend"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources" "$STAGE/ExecProxy.iconset"
mkdir -p "$STAGE/frontend" "$FRONTEND/dist"
cp -R "$FRONTEND"/{src,package.json,package-lock.json,build.mjs} "$STAGE/frontend"
(cd "$STAGE/frontend" && npm ci --no-audit --no-fund --prefer-offline && npm run build)
cp "$STAGE/frontend/dist/"{panel.js,panel.css,index.html} "$FRONTEND/dist/"
go -C "$ROOT_DIR/desktop" run ./cmd/icon "$STAGE/ExecProxy.iconset"
iconutil -c icns "$STAGE/ExecProxy.iconset" -o "$APP/Contents/Resources/ExecProxy.icns"
render Info.plist "$APP/Contents/Info.plist"

PANEL_LDFLAGS="$LDFLAGS"
if [[ "$PANEL_TAGS" == production,devtools ]]; then
  PANEL_LDFLAGS+=" -X main.enableDevTools=true"
  echo "已为 $PRODUCT.app 启用开发者工具"
fi
build_panel_slice() {
  CGO_ENABLED=1 GOOS=darwin GOARCH="$1" MACOSX_DEPLOYMENT_TARGET=12.0 \
    go -C "$ROOT_DIR/desktop" build -tags "$PANEL_TAGS" -trimpath -ldflags "$PANEL_LDFLAGS" -o "$2" .
}
EXECUTABLE="$APP/Contents/MacOS/ExecProxy"
if [[ "$ARCH" == universal ]]; then
  build_panel_slice arm64 "$STAGE/panel-arm64"
  build_panel_slice amd64 "$STAGE/panel-amd64"
  lipo -create -output "$EXECUTABLE" "$STAGE/panel-arm64" "$STAGE/panel-amd64"
else
  build_panel_slice "$ARCH" "$EXECUTABLE"
fi
source "$ROOT_DIR/packaging/macos/ripgrep.sh"
codesign --force --sign - --timestamp=none "$APP"
codesign --verify --strict --all-architectures --deep "$APP"

if [[ "$ARCH" == universal ]]; then
  mkdir -p "$STAGE/dmg"
  ditto "$APP" "$STAGE/dmg/$PRODUCT.app"
  ln -s /Applications "$STAGE/dmg/Applications"
  DMG_NAME="${PRODUCT}${PROFILE_SUFFIX}-$VERSION-darwin-universal.dmg"
  hdiutil create -ov -volname "$PRODUCT" -srcfolder "$STAGE/dmg" -format UDZO "$OUT_DIR/$DMG_NAME"
  (cd "$OUT_DIR" && shasum -a 256 "$DMG_NAME") > "$OUT_DIR/$DMG_NAME.sha256"
  ditto "$APP" "$OUT_DIR/$PRODUCT.app"
fi
