#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GPUI_DIR="${ROOT_DIR}/desktop/hive-gpui"
OUT_APP="${ROOT_DIR}/bin/Hive.app"

export PATH="${HOME}/.cargo/bin:${PATH}"
if [[ -z "${SDKROOT:-}" && -d "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk" ]]; then
  export SDKROOT="/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk"
fi

if ! command -v cargo >/dev/null 2>&1; then
  echo "missing cargo toolchain: please install Rust stable (https://rustup.rs)" >&2
  exit 1
fi

if [[ ! -f "${GPUI_DIR}/Cargo.toml" ]]; then
  echo "missing Rust GPUI project: ${GPUI_DIR}/Cargo.toml" >&2
  exit 1
fi

resolve_default_app_version() {
  local exact_tag latest_tag stripped major minor patch
  exact_tag="$(git -C "${ROOT_DIR}" describe --tags --exact-match --match 'v[0-9]*' 2>/dev/null || true)"
  if [[ -n "${exact_tag}" ]]; then
    echo "${exact_tag#v}"
    return
  fi
  latest_tag="$(git -C "${ROOT_DIR}" tag -l 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname 2>/dev/null | head -n 1 || true)"
  if [[ -n "${latest_tag}" ]]; then
    stripped="${latest_tag#v}"
    IFS='.' read -r major minor patch <<< "${stripped}"
    major="${major:-0}"
    minor="${minor:-3}"
    patch="${patch:-0}"
    echo "${major}.${minor}.$((patch + 1))"
    return
  fi
  echo "0.3.2"
}

APP_VERSION="${HIVE_APP_VERSION:-$(resolve_default_app_version)}"
APP_VERSION="${APP_VERSION#v}"
export HIVE_APP_VERSION="${APP_VERSION}"
APP_BUILD="${HIVE_APP_BUILD:-5}"

echo "==> 编译原生 Rust GPUI 桌面端 (hive-gpui release, v${APP_VERSION})..."
cargo build --release --manifest-path "${GPUI_DIR}/Cargo.toml"

BIN_PATH="${GPUI_DIR}/target/release/hive-desktop"
if [[ ! -x "${BIN_PATH}" ]]; then
  echo "compiled binary missing: ${BIN_PATH}" >&2
  exit 1
fi

echo "==> 组装原生 macOS App Bundle: ${OUT_APP}"
rm -rf "${OUT_APP}"
mkdir -p "${OUT_APP}/Contents/MacOS" "${OUT_APP}/Contents/Resources"
cp "${BIN_PATH}" "${OUT_APP}/Contents/MacOS/HiveDesktop"
chmod +x "${OUT_APP}/Contents/MacOS/HiveDesktop"

ICON_ICNS="${ROOT_DIR}/desktop/assets/AppIcon.icns"
ICON_SCRIPT="${ROOT_DIR}/scripts/generate-macos-icon.swift"
if [[ ! -f "${ICON_ICNS}" && -f "${ICON_SCRIPT}" ]] && command -v swift >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
  echo "==> 生成 macOS 原生应用图标 (AppIcon.icns)..."
  swift "${ICON_SCRIPT}"
fi
if [[ -f "${ICON_ICNS}" ]]; then
  cp "${ICON_ICNS}" "${OUT_APP}/Contents/Resources/AppIcon.icns"
else
  echo "warning: missing macOS app icon: ${ICON_ICNS}" >&2
fi

FONTS_SRC_DIR="${ROOT_DIR}/desktop/assets/fonts"
if [[ -d "${FONTS_SRC_DIR}" ]]; then
  mkdir -p "${OUT_APP}/Contents/Resources/Fonts"
  cp "${FONTS_SRC_DIR}"/*.ttf "${OUT_APP}/Contents/Resources/Fonts/" 2>/dev/null || true
  if [[ -f "${FONTS_SRC_DIR}/OFL-LICENSE.md" ]]; then
    cp "${FONTS_SRC_DIR}/OFL-LICENSE.md" "${OUT_APP}/Contents/Resources/Fonts/"
  fi
fi

# APP_VERSION / APP_BUILD already resolved before cargo build so binary & Info.plist match.

cat > "${OUT_APP}/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>ATSApplicationFontsPath</key>
  <string>Fonts</string>
  <key>CTRegisterBundleFonts</key>
  <true/>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleDisplayName</key>
  <string>Hive</string>
  <key>CFBundleExecutable</key>
  <string>HiveDesktop</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>CFBundleIconName</key>
  <string>AppIcon</string>
  <key>CFBundleIdentifier</key>
  <string>com.wanyakun.hive.desktop</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>Hive</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>${APP_VERSION}</string>
  <key>CFBundleVersion</key>
  <string>${APP_BUILD}</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>NSMicrophoneUsageDescription</key>
  <string>Hive 需要麦克风权限以支持 agy Voice 语音对话及终端内语音/录音工具。</string>
  <key>NSAudioCaptureUsageDescription</key>
  <string>Hive 需要音频采集权限以支持终端语音与音频录制工具。</string>
  <key>NSLocalNetworkUsageDescription</key>
  <string>Hive 需要本地网络权限，以允许终端和智能体访问局域网开发服务与真机调试设备。</string>
  <key>NSAppleEventsUsageDescription</key>
  <string>Hive 需要自动化权限，以允许终端和智能体运行控制本地应用的 AppleScript/自动化脚本。</string>
  <key>NSCameraUsageDescription</key>
  <string>Hive 需要摄像头权限，以支持本地 WebView 调试或终端视频采集工具。</string>
  <key>NSAppTransportSecurity</key>
  <dict>
    <key>NSAllowsArbitraryLoads</key>
    <true/>
    <key>NSAllowsLocalNetworking</key>
    <true/>
  </dict>
</dict>
</plist>
PLIST

SIGN_HELPER="${ROOT_DIR}/scripts/ensure-macos-signing-cert.sh"
SIGN_ID="${HIVE_CODESIGN_IDENTITY:-}"
if [[ -z "${SIGN_ID}" && "${GITHUB_ACTIONS:-false}" != "true" && -x "${SIGN_HELPER}" ]]; then
  SIGN_ID="$("${SIGN_HELPER}" 2>/dev/null || echo "-")"
fi
if [[ -z "${SIGN_ID}" ]]; then
  SIGN_ID="-"
fi

if command -v codesign >/dev/null 2>&1; then
  echo "==> 代码签名 (Identity: ${SIGN_ID})..."
  if [[ "${SIGN_ID}" != "-" ]]; then
    if ! codesign --force --deep --options runtime --sign "${SIGN_ID}" "${OUT_APP}" 2>/dev/null \
      && ! codesign --force --deep --sign "${SIGN_ID}" "${OUT_APP}" 2>/dev/null; then
      echo "warning: 固定证书签名未能非交互完成，已回退 ad-hoc 签名（可在钥匙串信任 \"${SIGN_ID}\" 后重试）" >&2
      codesign --force --deep --sign - "${OUT_APP}" >/dev/null 2>&1 || true
    fi
  else
    codesign --force --deep --sign - "${OUT_APP}" >/dev/null 2>&1 || true
  fi
fi
touch "${OUT_APP}"

echo "==> 原生二进制链接验证 (Metal / AppKit):"
otool -L "${OUT_APP}/Contents/MacOS/HiveDesktop" | grep -E "Metal|AppKit|CoreText|WebKit|QuartzCore" || true
file "${OUT_APP}/Contents/MacOS/HiveDesktop"
du -sh "${OUT_APP}"
