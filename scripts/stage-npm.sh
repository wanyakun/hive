#!/usr/bin/env bash
set -euo pipefail

# Stage multi-platform @wanyakun/hive npm packages (aligned with optionalDependencies layout).
# Usage: bash scripts/stage-npm.sh --version 0.1.0 --out dist/npm [--current-only]

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
VERSION="0.1.0"
OUT_DIR="$ROOT_DIR/dist/npm"
CURRENT_ONLY=0

while [ $# -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="${2#v}"
      shift 2
      ;;
    --out)
      OUT_DIR="$2"
      shift 2
      ;;
    --current-only)
      CURRENT_ONLY=1
      shift
      ;;
    *)
      echo "未知参数: $1" >&2
      exit 1
      ;;
  esac
done

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR/hive/bin"

cp "$ROOT_DIR/packaging/npm/hive/bin/hive.js" "$OUT_DIR/hive/bin/hive.js"
chmod +x "$OUT_DIR/hive/bin/hive.js"
cp "$ROOT_DIR/packaging/npm/hive/postinstall.js" "$OUT_DIR/hive/postinstall.js"

# Normalize semver for package.json (fallback to 0.1.0 if git describe produced commit hash).
PKG_VER="$VERSION"
if ! echo "$PKG_VER" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+'; then
  PKG_VER="0.1.0"
fi

sed "s/\"0.1.0\"/\"$PKG_VER\"/g" "$ROOT_DIR/packaging/npm/hive/package.json" > "$OUT_DIR/hive/package.json"

TARGETS=("darwin:arm64:darwin:arm64" "darwin:amd64:darwin:x64" "linux:arm64:linux:arm64" "linux:amd64:linux:x64")
if [ "$CURRENT_ONLY" -eq 1 ]; then
  HOST_OS="$(go env GOOS)"
  HOST_ARCH="$(go env GOARCH)"
  NPM_ARCH="$HOST_ARCH"
  [ "$HOST_ARCH" = "amd64" ] && NPM_ARCH="x64"
  TARGETS=("${HOST_OS}:${HOST_ARCH}:${HOST_OS}:${NPM_ARCH}")
fi

for entry in "${TARGETS[@]}"; do
  IFS=':' read -r goos goarch npm_os npm_arch <<< "$entry"
  pkg_dir="$OUT_DIR/platforms/${npm_os}-${npm_arch}"
  mkdir -p "$pkg_dir/bin"
  echo "Building $goos/$goarch -> $pkg_dir/bin/hive"
  (cd "$ROOT_DIR" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -ldflags "-s -w -X main.Version=v$PKG_VER" -o "$pkg_dir/bin/hive" ./cmd/hive)
  sed -e "s/{{PLATFORM}}/$npm_os/g" -e "s/{{ARCH}}/$npm_arch/g" -e "s/{{VERSION}}/$PKG_VER/g" \
    "$ROOT_DIR/packaging/npm/platform-template/package.json" > "$pkg_dir/package.json"
done

echo "已组装 npm 多平台分发包至: $OUT_DIR"
