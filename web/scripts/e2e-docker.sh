#!/usr/bin/env bash
# Run Playwright E2E tests inside the official Playwright Docker image.
#
# The container provides Chromium + all system dependencies (display server,
# GPU libraries, fonts) so requestAnimationFrame and the compositor work
# correctly regardless of the host's display environment.
#
# Usage: ./scripts/e2e-docker.sh [playwright test args...]
# Called by: npm run test:e2e (after the vite build step)
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
WEB_DIR="$(dirname "$SCRIPT_DIR")"
REPO_DIR="$(dirname "$WEB_DIR")"

# Resolve @playwright/test via node's module resolution from the web dir so this
# works whether the dep is hoisted to the repo-root node_modules (npm workspace)
# or lives in web/node_modules (standalone).
PW_VERSION=$(cd "$WEB_DIR" && node -p "require('@playwright/test/package.json').version")
IMAGE="mcr.microsoft.com/playwright:v${PW_VERSION}-noble"

GOROOT="$(go env GOROOT 2>/dev/null || true)"
if [ -z "$GOROOT" ]; then
  echo "error: go not found — the E2E global-setup builds the server binary" >&2
  exit 1
fi
GO_PKG_DIR="$(dirname "$(dirname "$GOROOT")")"

# SHOKA_FRONTEND_BUILD_ID (the id of the tree, `go run ./build/frontend -id`) and CI are passed through
# from this script's environment when they are set there (`-e NAME` with no value), and not invented
# when they are not: web/tests/e2e/served-bundle.spec.ts compares the served page with the id, and
# fails instead of skipping when CI=true and the id is missing.
#
# --ipc=host is required: Chromium's compositor uses shared memory and would
# otherwise exhaust the container's small default /dev/shm and crash renderers.
# We do NOT use --network=host: the E2E flow is fully self-contained inside the
# container (the Shoka server is built and run here, the browser connects to it
# over container-localhost — no host.docker.internal, no -p publish, no
# external_url), so Docker's default isolated bridge network is sufficient and
# strictly better: the container's ports live in their own namespace and cannot
# collide with host processes (the original rohrpost :8097 failure class). The
# dynamic :0/self-report port mechanism still handles the non-docker local run
# and same-namespace concurrency.
exec docker run --rm \
  --ipc=host \
  -v "$REPO_DIR:/work" \
  -v "$GOROOT:$GOROOT:ro" \
  -v "$GO_PKG_DIR:$GO_PKG_DIR:ro" \
  -v "${GOPATH:-$HOME/go}:/root/go" \
  -v "${HOME}/.cache/go-build:/root/.cache/go-build" \
  -w /work/web \
  -e "PATH=$GOROOT/bin:/usr/local/bin:/usr/bin:/bin" \
  -e "GOROOT=$GOROOT" \
  -e "GOPATH=/root/go" \
  -e "GOFLAGS=-buildvcs=false" \
  -e "HOME=/root" \
  -e SHOKA_FRONTEND_BUILD_ID \
  -e CI \
  "$IMAGE" \
  npx playwright test "$@"
