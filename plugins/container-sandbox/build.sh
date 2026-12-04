#!/usr/bin/env bash
# Build gotty-sandbox:latest container image for the GoTTY container-sandbox plugin.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
IMAGE_NAME="${GOTTY_SANDBOX_IMAGE:-gotty-sandbox:latest}"

# Detect container runtime (respecting CONTAINER_RUNTIME if provided by caller)
RUNTIME="${CONTAINER_RUNTIME:-}"
if [ -z "${RUNTIME}" ]; then
    if command -v docker >/dev/null 2>&1; then
        RUNTIME="docker"
    elif command -v podman >/dev/null 2>&1; then
        RUNTIME="podman"
    else
        echo "ERROR: Neither docker nor podman found in PATH." >&2
        exit 1
    fi
fi

SUDO_CMD=""
if [ "$(id -u)" -ne 0 ] && [ "${GOTTY_USE_SUDO:-1}" = "1" ]; then
    SUDO_CMD="sudo"
fi

STAGED_GODL=0
cleanup() {
    if [ "${STAGED_GODL}" -eq 1 ]; then
        rm -f "${SCRIPT_DIR}/godl"
    fi
}
trap cleanup EXIT

# Stage godl into local plugin build context cleanly
if [ ! -f "${SCRIPT_DIR}/godl" ]; then
    STAGED_GODL=1
    if [ -f "${REPO_ROOT}/godl" ]; then
        cp -f "${REPO_ROOT}/godl" "${SCRIPT_DIR}/godl"
    elif [ -f /usr/local/bin/godl ]; then
        cp -f /usr/local/bin/godl "${SCRIPT_DIR}/godl"
    elif command -v godl >/dev/null 2>&1; then
        cp -f "$(command -v godl)" "${SCRIPT_DIR}/godl"
    elif [ -d "${REPO_ROOT}/cmd/godl" ] && command -v go >/dev/null 2>&1; then
        (cd "${REPO_ROOT}" && CGO_ENABLED=0 go build -o "${SCRIPT_DIR}/godl" ./cmd/godl)
    else
        cat <<'EOF' > "${SCRIPT_DIR}/godl"
#!/usr/bin/env sh
echo "godl binary was not present at image build time; mount /usr/local/bin/godl from host." >&2
exit 1
EOF
    fi
    chmod 0755 "${SCRIPT_DIR}/godl"
fi

echo "==> [container-sandbox] Building ${IMAGE_NAME} with ${RUNTIME}..."
${SUDO_CMD} "${RUNTIME}" build -t "${IMAGE_NAME}" -f "${SCRIPT_DIR}/Containerfile" "${SCRIPT_DIR}"
echo "==> [container-sandbox] Built ${IMAGE_NAME} successfully."
