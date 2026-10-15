#!/usr/bin/env bash
# Cross-compile the daemon for Android arm64 and package the Magisk module zip.
set -euo pipefail

cd "$(dirname "$0")/.."

OUT_DIR="${OUT_DIR:-dist}"
MODULE_DIR="$OUT_DIR/module"
BIN_DIR="$MODULE_DIR/bin"
CERT_DIR="$MODULE_DIR/certs"
MODULE_OUT="$OUT_DIR/ntfy-bridge-magisk.zip"
CACERT_SOURCE="${CACERT_SOURCE:-/etc/ssl/cert.pem}"

mkdir -p "$BIN_DIR" "$CERT_DIR"
rm -f "$MODULE_OUT"

echo "=== Building ntfy-bridge daemon ==="
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOCACHE="${GOCACHE:-/tmp/gocache}" \
  go build -ldflags="-s -w" -o "$BIN_DIR/ntfy-bridged" .

echo "=== Preparing Magisk module ==="
if [ ! -f "$CACERT_SOURCE" ]; then
  echo "ERROR: CA bundle not found at $CACERT_SOURCE"
  exit 1
fi

cp module.prop "$MODULE_DIR/module.prop"
cp service.sh "$MODULE_DIR/service.sh"
cp customize.sh "$MODULE_DIR/customize.sh"
cp "$CACERT_SOURCE" "$CERT_DIR/cacert.pem"
chmod +x "$MODULE_DIR/service.sh" "$MODULE_DIR/customize.sh" "$BIN_DIR/ntfy-bridged"

echo "=== Packaging module ==="
(
  cd "$MODULE_DIR"
  zip -qr "../$(basename "$MODULE_OUT")" .
)

echo "Created: $MODULE_OUT"
