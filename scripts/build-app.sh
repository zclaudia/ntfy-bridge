#!/usr/bin/env bash
# Build the console shell APK (debug) into dist/.
set -euo pipefail

cd "$(dirname "$0")/.."

OUT_DIR="${OUT_DIR:-dist}"
APK_OUT="$OUT_DIR/ntfy-bridge-console.apk"

if [ -z "${ANDROID_HOME:-}" ]; then
  if [ -d "$HOME/Library/Android/sdk" ]; then
    export ANDROID_HOME="$HOME/Library/Android/sdk"
  else
    echo "ERROR: ANDROID_HOME not set and ~/Library/Android/sdk not found"
    exit 1
  fi
fi

echo "=== Building console APK ==="
(
  cd android
  ./gradlew --no-daemon assembleDebug
)

mkdir -p "$OUT_DIR"
cp android/app/build/outputs/apk/debug/app-debug.apk "$APK_OUT"
echo "Created: $APK_OUT"
