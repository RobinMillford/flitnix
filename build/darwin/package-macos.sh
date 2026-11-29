#!/usr/bin/env bash
set -euo pipefail

# Packages macOS Finder Quick Action workflow and optional ShareExtension into a built Flitnix.app bundle.
APP_BUNDLE="${1:-build/bin/Flitnix.app}"
SERVICES_DIR="${HOME}/Library/Services"

if [ -d "${APP_BUNDLE}" ]; then
  echo "Staging Quick Action workflow into ${APP_BUNDLE}/Contents/Library/Services..."
  mkdir -p "${APP_BUNDLE}/Contents/Library/Services"
  cp -R "build/darwin/QuickAction/Share with Flitnix.workflow" "${APP_BUNDLE}/Contents/Library/Services/"
fi

if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1 && [ -d "${APP_BUNDLE}" ]; then
  EXT_DIR="${APP_BUNDLE}/Contents/PlugIns/FlitnixShareExtension.appex"
  mkdir -p "${EXT_DIR}/Contents/MacOS"
  cp "build/darwin/ShareExtension/Info.plist" "${EXT_DIR}/Contents/Info.plist"
  swiftc -parse-as-library \
    -framework Cocoa -framework UniformTypeIdentifiers \
    -Xlinker -e -Xlinker _NSExtensionMain \
    "build/darwin/ShareExtension/ShareViewController.swift" \
    -o "${EXT_DIR}/Contents/MacOS/ShareExtension"
  echo "Built macOS Share Extension: ${EXT_DIR}"
fi

if [ "$(uname -s)" = "Darwin" ]; then
  mkdir -p "${SERVICES_DIR}"
  cp -R "build/darwin/QuickAction/Share with Flitnix.workflow" "${SERVICES_DIR}/"
  echo "Installed Finder Quick Action: ${SERVICES_DIR}/Share with Flitnix.workflow"
fi
