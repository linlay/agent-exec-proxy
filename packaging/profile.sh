# Sourced by the native package builders. Validate once, then use exactly
# that environment for the application name, sample configuration and binaries.
if [[ -n "${ENV_ZIP+x}" && -z "$ENV_ZIP" ]]; then
  echo "ENV_ZIP 为空，请检查 ./package.sh exec-proxy <环境名> 的输出。" >&2
  exit 1
fi
if [[ -n "${ENV_ZIP:-}" && -n "${ENV_NAME:-}" ]]; then
  echo "Choose ENV_NAME or ENV_ZIP, not both." >&2
  exit 1
fi
if [[ -n "${ENV_ZIP:-}" ]]; then
  ENV_FILE="$ENV_ZIP"
  [[ "$ENV_FILE" = /* ]] || ENV_FILE="$PWD/$ENV_FILE"
else
  case "${ENV_NAME:-zenmind}" in
    zenmind|cutej-dev|cutej-prod) ENV_FILE="$ROOT_DIR/internal/config/env.${ENV_NAME:-zenmind}.json" ;;
    *) echo "Unknown ENV_NAME: $ENV_NAME" >&2; exit 1 ;;
  esac
fi
if [[ ! -f "$ENV_FILE" ]]; then
  echo "找不到执行控制器环境文件 $ENV_FILE" >&2
  exit 1
fi
profile="$(go -C "$ROOT_DIR" run ./tools/packenv -stage "$STAGE" -brand "${BRAND:-}" "$ENV_FILE")"
LDFLAGS+=" -X github.com/linlay/agent-exec-proxy/internal/config.bundledOverride=$profile"
PRODUCT="$(cat "$STAGE/product-name")"
BUNDLE_ID="$(cat "$STAGE/bundle-id")"
DEPLOYMENT="$(cat "$STAGE/environment-id")"
PROFILE_SUFFIX=""
if [[ -n "$DEPLOYMENT" && "$DEPLOYMENT" != zenmind ]]; then
  PROFILE_SUFFIX="-$DEPLOYMENT"
fi
echo "执行控制器 · $PRODUCT · ${DEPLOYMENT:-custom} · $ENV_FILE" >&2
OUT_DIR="${OUT_DIR:-$ROOT_DIR/dist/packages${PROFILE_SUFFIX:+/$DEPLOYMENT}}"
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
