#!/usr/bin/env bash
set -euo pipefail

# Official installer for Hive (`hive` CLI + optional macOS `Hive.app` desktop).
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh -s -- --desktop
#   bash scripts/install.sh --from-source [--desktop] [--bin-dir ~/.local/bin] [--app-dir ~/Applications]

REPO="${HIVE_RELEASE_REPO:-wanyakun/hive}"
VERSION="${HIVE_VERSION:-latest}"
BIN_DIR="${HIVE_BIN_DIR:-$HOME/.local/bin}"
APP_DIR="${HIVE_APP_DIR:-$HOME/Applications}"
FROM_SOURCE=0
INSTALL_DESKTOP=0

while [ $# -gt 0 ]; do
  case "$1" in
    --from-source)
      FROM_SOURCE=1
      shift
      ;;
    --desktop)
      INSTALL_DESKTOP=1
      shift
      ;;
    --bin-dir)
      BIN_DIR="$2"
      shift 2
      ;;
    --app-dir)
      APP_DIR="$2"
      shift 2
      ;;
    --version)
      VERSION="$2"
      shift 2
      ;;
    -h|--help)
      echo "用法: install.sh [--desktop] [--from-source] [--bin-dir <dir>] [--app-dir <dir>] [--version <vX.Y.Z|latest>]"
      exit 0
      ;;
    *)
      echo "未知参数: $1" >&2
      exit 1
      ;;
  esac
done

verify_sha256() {
  local file_path="$1"
  local file_name="$2"
  local checksums_file="$3"
  local expected_sha actual_sha
  expected_sha="$(grep "  ${file_name}$" "$checksums_file" | awk '{print $1}' | head -n 1 || true)"
  if [ -z "$expected_sha" ]; then
    return 0
  fi
  if command -v shasum >/dev/null 2>&1; then
    actual_sha="$(shasum -a 256 "$file_path" | awk '{print $1}')"
  elif command -v sha256sum >/dev/null 2>&1; then
    actual_sha="$(sha256sum "$file_path" | awk '{print $1}')"
  else
    return 0
  fi
  if [ -n "$actual_sha" ] && [ "$actual_sha" != "$expected_sha" ]; then
    echo "SHA256 校验失败 ($file_name): expected=$expected_sha actual=$actual_sha" >&2
    exit 1
  fi
}

mkdir -p "$BIN_DIR"

if [ "$FROM_SOURCE" -eq 1 ]; then
  SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
  echo "正在从源码编译 hive CLI..."
  BUILD_TMP="$(mktemp -d)"
  trap 'rm -rf "$BUILD_TMP"' EXIT
  GIT_VER="$(git -C "$ROOT_DIR" describe --tags --always --dirty 2>/dev/null || echo v0.3.0)"
  (cd "$ROOT_DIR" && CGO_ENABLED=0 go build -ldflags "-s -w -X main.Version=$GIT_VER" -o "$BUILD_TMP/hive" ./cmd/hive)
  "$BUILD_TMP/hive" install --bin-dir "$BIN_DIR"

  if [ "$INSTALL_DESKTOP" -eq 1 ]; then
    if [ "$(uname -s)" != "Darwin" ]; then
      echo "提示: --desktop 当前仅支持 macOS，已跳过桌面端构建。" >&2
      exit 0
    fi
    echo "正在从源码编译 macOS 桌面端 Hive.app..."
    HIVE_APP_VERSION="${GIT_VER#v}" bash "$ROOT_DIR/scripts/build-macos-app.sh"
    mkdir -p "$APP_DIR"
    rm -rf "$APP_DIR/Hive.app"
    ditto "$ROOT_DIR/bin/Hive.app" "$APP_DIR/Hive.app"
    echo "Hive.app 已安装至: $APP_DIR/Hive.app"
  fi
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

verify_sha256 "$TMP_DIR/$ARCHIVE" "$ARCHIVE" "$TMP_DIR/checksums.txt"

tar -xzf "$TMP_DIR/$ARCHIVE" -C "$TMP_DIR"
chmod +x "$TMP_DIR/hive"
"$TMP_DIR/hive" install --bin-dir "$BIN_DIR"

if [ "$INSTALL_DESKTOP" -eq 1 ]; then
  if [ "$OS" != "darwin" ]; then
    echo "提示: --desktop 当前仅提供 macOS 安装包，CLI 已安装完成。" >&2
    exit 0
  fi
  DESKTOP_ZIP="Hive-Desktop-${VER_NUM}-macos-${ARCH}.zip"
  echo "正在下载 macOS 桌面端 $BASE_URL/$DESKTOP_ZIP ..."
  curl -fsSL "$BASE_URL/$DESKTOP_ZIP" -o "$TMP_DIR/$DESKTOP_ZIP"
  verify_sha256 "$TMP_DIR/$DESKTOP_ZIP" "$DESKTOP_ZIP" "$TMP_DIR/checksums.txt"

  EXTRACT_DIR="$TMP_DIR/desktop"
  mkdir -p "$EXTRACT_DIR" "$APP_DIR"
  ditto -xk "$TMP_DIR/$DESKTOP_ZIP" "$EXTRACT_DIR"
  if [ ! -d "$EXTRACT_DIR/Hive.app" ]; then
    echo "桌面端压缩包内未找到 Hive.app" >&2
    exit 1
  fi
  rm -rf "$APP_DIR/Hive.app"
  ditto "$EXTRACT_DIR/Hive.app" "$APP_DIR/Hive.app"
  echo "Hive.app 已安装至: $APP_DIR/Hive.app"
  echo "提示: 若首次打开提示未签名/来自未知开发者，可右键 Hive.app 选择「打开」，或执行: xattr -dr com.apple.quarantine \"$APP_DIR/Hive.app\""
fi
