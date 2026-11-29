#!/usr/bin/env bash
set -euo pipefail

# Stages the Finder Quick Action inside the built Flitnix.app bundle. The
# workflow hands selected files to the running app through OnFileOpen, which
# is the supported macOS file-open path. It is intentionally not installed
# into the build machine's ~/Library/Services, and no Share Extension is
# bundled: the repository has no Xcode target/entitlements to build and sign
# a working .appex.
APP_BUNDLE="${1:-build/bin/Flitnix.app}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORKFLOW_SRC="${REPO_ROOT}/build/darwin/QuickAction/Share with Flitnix.workflow"

if [ ! -d "${APP_BUNDLE}" ]; then
  echo "macOS app bundle not found: ${APP_BUNDLE}" >&2
  exit 1
fi
if [ ! -d "${WORKFLOW_SRC}" ]; then
  echo "Finder Quick Action workflow not found: ${WORKFLOW_SRC}" >&2
  exit 1
fi

SERVICES_DIR="${APP_BUNDLE}/Contents/Library/Services"
mkdir -p "${SERVICES_DIR}"
rm -rf "${SERVICES_DIR}/Share with Flitnix.workflow"
cp -R "${WORKFLOW_SRC}" "${SERVICES_DIR}/"
echo "Staged Finder Quick Action in ${SERVICES_DIR}"
