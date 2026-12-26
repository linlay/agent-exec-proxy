#!/usr/bin/env bash
# Package ripgrep with the app so Finder launches do not depend on a shell PATH.
RG_DIR="${RG_DIR:-$ROOT_DIR/../agent-platform-builtins/ripgrep/15.1.0}"
stage_search() {
  local arch="$1" cpu expected archive
  case "$arch" in
    arm64)
      cpu=aarch64
      expected=4fdf1d8365af224bc70e3c1490d8461d859c37cc70e739a11e987af0215f3e94
      archive=378e973289176ca0c6054054ee7f631a065874a352bf43f0fa60ef079b6ba715 ;;
    amd64)
      cpu=x86_64
      expected=3bafa7e6ee51ba3ac4ed065883484a309be09b26ea6dad561ae4049bfe049c50
      archive=64811cb24e77cac3057d6c40b63ac9becf9082eedd54ca411b475b755d334882 ;;
    *) return 1 ;;
  esac
  local base="ripgrep-15.1.0-$cpu-apple-darwin"
  if [[ -f "$RG_DIR/darwin-$arch/rg" ]]; then
    cp -X "$RG_DIR/darwin-$arch/rg" "$STAGE/rg-$arch"
    cp -X "$RG_DIR/LICENSE-MIT" "$APP/Contents/Resources/ripgrep-LICENSE-MIT"
  else
    curl --fail --location --silent --show-error --retry 3 "https://github.com/BurntSushi/ripgrep/releases/download/15.1.0/$base.tar.gz" -o "$STAGE/$base.tar.gz"
    (cd "$STAGE" && echo "$archive  $base.tar.gz" | shasum -a 256 -c - && tar -xzf "$base.tar.gz" "$base/rg" "$base/LICENSE-MIT")
    cp "$STAGE/$base/rg" "$STAGE/rg-$arch"
    cp "$STAGE/$base/LICENSE-MIT" "$APP/Contents/Resources/ripgrep-LICENSE-MIT"
  fi
  (cd "$STAGE" && echo "$expected  rg-$arch" | shasum -a 256 -c -)
}
RG="$APP/Contents/MacOS/rg"
if [[ "$ARCH" == universal ]]; then
  stage_search arm64
  stage_search amd64
  lipo -create -output "$RG" "$STAGE/rg-arm64" "$STAGE/rg-amd64"
else
  stage_search "$ARCH"
  cp "$STAGE/rg-$ARCH" "$RG"
fi
chmod 0755 "$RG"
codesign --force --sign - --timestamp=none "$RG"
