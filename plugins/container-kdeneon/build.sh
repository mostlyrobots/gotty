#!/usr/bin/env bash
# Stage webshine_host_agent + version.txt and build gotty-kdeneon:latest image.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
IMAGE_NAME="${GOTTY_KDENEON_IMAGE:-gotty-kdeneon:latest}"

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

is_elf_binary() {
    local f="$1"
    [ -f "$f" ] || return 1
    [ "$(head -c 4 "$f" 2>/dev/null | od -An -tx1 | tr -d ' \n')" = "7f454c46" ]
}

# Optional extraction from running webshine-dev build container if present
if command -v podman >/dev/null 2>&1 && podman ps --format '{{.Names}}' 2>/dev/null | grep -qx "webshine-dev"; then
    podman exec -w /home/lcoady/projects/webshine webshine-dev sh -c '
        if [ -f bazel-bin/agent/webshine_host_agent ] && [ "$(head -c 4 bazel-bin/agent/webshine_host_agent | od -An -tx1 | tr -d " \n")" = "7f454c46" ]; then
            mkdir -p /tmp/webshine_build &&
            cp -Lf bazel-bin/agent/webshine_host_agent /tmp/webshine_build/webshine_host_agent &&
            chmod 0755 /tmp/webshine_build/webshine_host_agent
        fi
    ' 2>/dev/null || true
fi

# Locate Linux ELF webshine_host_agent across standard staging paths
SELECTED_AGENT=""
for candidate in \
    "/tmp/webshine_build/webshine_host_agent" \
    "/tmp/webshine_build/webshine_host_agent_linux_x86_64" \
    "/home/lcoady/projects/webshine/bazel-bin/agent/webshine_host_agent" \
    "/usr/local/bin/webshine_host_agent" \
    "${SCRIPT_DIR}/webshine_host_agent"; do
    if is_elf_binary "${candidate}"; then
        SELECTED_AGENT="${candidate}"
        break
    fi
done

if [ -z "${SELECTED_AGENT}" ]; then
    if [ "${GOTTY_REQUIRE_WEBSHINE:-0}" = "1" ]; then
        echo "ERROR: [container-kdeneon] Valid Linux ELF webshine_host_agent binary not found in /tmp/webshine_build, /home/lcoady/projects/webshine/bazel-bin/agent, /usr/local/bin, or ${SCRIPT_DIR}." >&2
        exit 1
    fi
    echo "WARNING: [container-kdeneon] webshine_host_agent Linux ELF binary not found; skipping ${IMAGE_NAME} build." >&2
    exit 0
fi

if [ "$(realpath "${SELECTED_AGENT}" 2>/dev/null || echo "${SELECTED_AGENT}")" != "$(realpath "${SCRIPT_DIR}/webshine_host_agent" 2>/dev/null || echo "${SCRIPT_DIR}/webshine_host_agent")" ]; then
    cp -fL "${SELECTED_AGENT}" "${SCRIPT_DIR}/webshine_host_agent"
fi
chmod 0755 "${SCRIPT_DIR}/webshine_host_agent" "${SCRIPT_DIR}/bin/gotty-init-"*

# Stage version.txt metadata
if [ -x /home/lcoady/projects/webshine/tools/workspace_status.sh ]; then
    (
        cd /home/lcoady/projects/webshine
        ver="$(bash ./tools/workspace_status.sh | awk '/^STABLE_WEBSHINE_VERSION / {print $2}')"
        if [ -z "$(git status --porcelain -- agent audio broker codec common files hal/linux proto transport 2>/dev/null)" ]; then
            ver="${ver%-dirty}"
        fi
        if [ -n "${ver}" ]; then
            printf '%s\n' "${ver}" > "${SCRIPT_DIR}/version.txt"
        fi
    ) || true
elif [ -s /tmp/webshine_build/version.txt ] && [ ! -s "${SCRIPT_DIR}/version.txt" ]; then
    cp -f /tmp/webshine_build/version.txt "${SCRIPT_DIR}/version.txt"
fi

if [ ! -s "${SCRIPT_DIR}/version.txt" ]; then
    date -u '+%Y.%m.%d.%H.%M.0000000000' > "${SCRIPT_DIR}/version.txt"
fi
chmod 0644 "${SCRIPT_DIR}/version.txt"

STAGED_GODL=0
cleanup() {
    if [ "${STAGED_GODL}" -eq 1 ]; then
        rm -f "${SCRIPT_DIR}/godl"
    fi
}
trap cleanup EXIT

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

echo "==> [container-kdeneon] Building ${IMAGE_NAME} with ${RUNTIME} (agent=${SELECTED_AGENT})..."
${SUDO_CMD} "${RUNTIME}" build -t "${IMAGE_NAME}" -f "${SCRIPT_DIR}/Containerfile" "${SCRIPT_DIR}"
echo "==> [container-kdeneon] Built ${IMAGE_NAME} successfully."
