#!/usr/bin/env bash
set -euo pipefail

# Official installer for Hive (`hive`).
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh
#   bash scripts/install.sh --from-source [--bin-dir ~/.local/bin]

REPO="${HIVE_RELEASE_REPO:-wanyakun/hive}"
VERSION="${HIVE_VERSION:-latest}"
BIN_DIR="${HIVE_BIN_DIR:-$HOME/.local/bin}"
FROM_SOURCE=0

while [ $# -gt 0 ]; do
  case "$1" in
    --from-source)
      FROM_SOURCE=1
      shift
      ;;
    --bin-dir)
      BIN_DIR="$2"
      shift 2
      ;;
    --version)
      VERSION="$2"
      shift 2
      ;;
    -h|--help)
      echo "用法: install.sh [--from-source] [--bin-dir <dir>] [--version <vX.Y.Z|latest>]"
      exit 0
      ;;
    *)
      echo "未知参数: $1" >&2
      exit 1
      ;;
  esac
done

mkdir -p "$BIN_DIR"

if [ "$FROM_SOURCE" -eq 1 ]; then
  SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
  echo "正在从源码编译 hive..."
  BUILD_TMP="$(mktemp -d)"
  trap 'rm -rf "$BUILD_TMP"' EXIT
  GIT_VER="$(git -C "$ROOT_DIR" describe --tags --always --dirty 2>/dev/null || echo v0.1.0)"
  (cd "$ROOT_DIR" && CGO_ENABLED=0 go build -ldflags "-s -w -X main.Version=$GIT_VER" -o "$BUILD_TMP/hive" ./cmd/hive)
  "$BUILD_TMP/hive" install --bin-dir "$BIN_DIR"
  exit 0
fi

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$OS" in
  darwin|linux) ;;
  *)
    echo "暂不支持的操作系统: $OS" >&2
    exit 1
    ;;
esac
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "暂不支持的架构: $ARCH" >&2
    exit 1
    ;;
esac

if [ "$VERSION" = "latest" ]; then
  TAG="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
  if [ -z "$TAG" ]; then
    echo "无法从 GitHub Releases 获取最新版本（可在源码目录运行 bash scripts/install.sh --from-source）" >&2
    exit 1
  fi
else
  TAG="$VERSION"
fi

VER_NUM="${TAG#v}"
ARCHIVE="hive_${VER_NUM}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/$REPO/releases/download/$TAG"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "正在下载 $BASE_URL/$ARCHIVE ..."
curl -fsSL "$BASE_URL/$ARCHIVE" -o "$TMP_DIR/$ARCHIVE"
curl -fsSL "$BASE_URL/checksums.txt" -o "$TMP_DIR/checksums.txt"

EXPECTED_SHA="$(grep "  $ARCHIVE$" "$TMP_DIR/checksums.txt" | awk '{print $1}')"
if [ -n "$EXPECTED_SHA" ]; then
  if command -v shasum >/dev/null 2>&1; then
    ACTUAL_SHA="$(shasum -a 256 "$TMP_DIR/$ARCHIVE" | awk '{print $1}')"
  elif command -v sha256sum >/dev/null 2>&1; then
    ACTUAL_SHA="$(sha256sum "$TMP_DIR/$ARCHIVE" | awk '{print $1}')"
  else
    ACTUAL_SHA=""
  fi
  if [ -n "$ACTUAL_SHA" ] && [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    echo "SHA256 校验失败: expected=$EXPECTED_SHA actual=$ACTUAL_SHA" >&2
    exit 1
  fi
fi

tar -xzf "$TMP_DIR/$ARCHIVE" -C "$TMP_DIR"
chmod +x "$TMP_DIR/hive"
"$TMP_DIR/hive" install --bin-dir "$BIN_DIR"
