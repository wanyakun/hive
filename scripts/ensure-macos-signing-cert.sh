#!/usr/bin/env bash
set -euo pipefail

# Ensures a stable macOS code-signing identity so repeated local builds/updates keep a
# constant Designated Requirement and preserve macOS TCC folder permissions (Desktop,
# Documents, External Volumes) without re-prompting.
#
# Priority:
#   1. Explicit env var `HIVE_CODESIGN_IDENTITY` (e.g. "Developer ID Application: ...")
#   2. Valid Apple-rooted "Developer ID Application:" or "Apple Development:" identity in login keychain
#      (passes macOS usernoted SecKeyVerifySignature / SecTrustEvaluateIfNecessary so native
#      UNUserNotificationCenter banners display Hive.app's own AppIcon.icns)
#   3. Existing local certificate "Hive Local Code Signing" in login keychain
#   4. Auto-generate & import a 10-year self-signed code-signing certificate into login keychain
#   5. Graceful fallback to "-" (ad-hoc) if keychain is locked or non-interactive import fails

CERT_CN="${HIVE_LOCAL_SIGNING_CN:-Hive Local Code Signing}"
KEYCHAIN="${HOME}/Library/Keychains/login.keychain-db"

if [[ -n "${HIVE_CODESIGN_IDENTITY:-}" ]]; then
  echo "${HIVE_CODESIGN_IDENTITY}"
  exit 0
fi

if ! command -v security >/dev/null 2>&1 || ! command -v openssl >/dev/null 2>&1; then
  echo "-"
  exit 0
fi

find_trusted_apple_identity() {
  local prefix
  for prefix in "Developer ID Application:" "Apple Development:"; do
    local found
    found="$(security find-identity -v -p codesigning "${KEYCHAIN}" 2>/dev/null \
      | grep -F "\"${prefix}" \
      | head -n 1 \
      | sed -n 's/.*"\(.*\)".*/\1/p' || true)"
    if [[ -n "${found}" ]]; then
      echo "${found}"
      return 0
    fi
  done
  return 1
}

APPLE_ID="$(find_trusted_apple_identity || true)"
if [[ -n "${APPLE_ID}" ]]; then
  echo "${APPLE_ID}"
  exit 0
fi

find_identity() {
  security find-identity -v -p codesigning "${KEYCHAIN}" 2>/dev/null \
    | grep -F "\"${CERT_CN}\"" \
    | head -n 1 \
    | sed -n 's/.*"\(.*\)".*/\1/p' || true
}

EXISTING="$(find_identity)"
if [[ -n "${EXISTING}" ]]; then
  echo "${EXISTING}"
  exit 0
fi

if [[ ! -f "${KEYCHAIN}" ]]; then
  echo "-"
  exit 0
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

cat > "${TMP_DIR}/cert.cfg" <<EOF
[ req ]
default_bits       = 2048
distinguished_name = req_dn
x509_extensions    = v3_codesign
prompt             = no

[ req_dn ]
CN = ${CERT_CN}

[ v3_codesign ]
basicConstraints       = critical,CA:FALSE
keyUsage               = critical,digitalSignature
extendedKeyUsage       = critical,codeSigning
subjectKeyIdentifier   = hash
authorityKeyIdentifier = keyid:always,issuer
EOF

PASS="hive-local-sign-$$"

if ! openssl req -x509 -newkey rsa:2048 -nodes -sha256 -days 3650 \
  -config "${TMP_DIR}/cert.cfg" \
  -keyout "${TMP_DIR}/key.pem" \
  -out "${TMP_DIR}/cert.pem" >/dev/null 2>&1; then
  echo "-"
  exit 0
fi

if ! openssl pkcs12 -export -legacy \
  -inkey "${TMP_DIR}/key.pem" \
  -in "${TMP_DIR}/cert.pem" \
  -passout "pass:${PASS}" \
  -out "${TMP_DIR}/cert.p12" >/dev/null 2>&1; then
  openssl pkcs12 -export \
    -inkey "${TMP_DIR}/key.pem" \
    -in "${TMP_DIR}/cert.pem" \
    -passout "pass:${PASS}" \
    -out "${TMP_DIR}/cert.p12" >/dev/null 2>&1 || {
      echo "-"
      exit 0
    }
fi

security import "${TMP_DIR}/cert.p12" \
  -k "${KEYCHAIN}" \
  -P "${PASS}" \
  -T /usr/bin/codesign \
  -T /usr/bin/security >/dev/null 2>&1 || true

# Trust this self-signed certificate for local code signing in user trust settings (if permitted).
security add-trusted-cert -r trustRoot -p codeSign -k "${KEYCHAIN}" "${TMP_DIR}/cert.pem" >/dev/null 2>&1 || true

CREATED="$(find_identity)"
if [[ -n "${CREATED}" ]]; then
  echo "${CREATED}"
else
  # Certificate may exist in keychain without user trust override yet; check raw certificate presence.
  if security find-certificate -c "${CERT_CN}" "${KEYCHAIN}" >/dev/null 2>&1; then
    echo "${CERT_CN}"
  else
    echo "-"
  fi
fi
