# Architecture & Internals

This project extends the original single-command GoTTY server with a multi-session manager, `/etc/passwd` user resolution, a declarative container plugin registry with persistent singleton containers, native host PTY execution, file transfer handlers, and a local reverse proxy for web previews.

> [!IMPORTANT]
> GoTTY is not designed to run exposed to the internet on its own. It assumes an upstream reverse proxy (such as [Nginx Proxy Manager](https://nginxproxymanager.com/)) handles SSL/TLS termination and user authentication, forwarding the authenticated user identity over a local or internal network.

```mermaid
flowchart LR
    Browser["Browser (Svelte 5 + xterm.js)"]
    Proxy["Frontend Proxy (Nginx Proxy Manager)"]
    Server["GoTTY Server (REST + WebSocket)"]
    Auth["/etc/passwd & /etc/group Resolver"]
    SM["SessionManager (1MB RingBuffer per tab)"]
    Reg["PluginRegistry (plugins/*/plugin.yaml)"]
    HostPTY["Host Native PTY (UID/GID dropped)"]
    Sandbox["gotty-sandbox-<user> (Ubuntu CLI)"]
    KdeNeon["gotty-kdeneon-<user> (Plasma 6 + Webshine)"]

    Browser <-->|"HTTPS / WSS"| Proxy
    Proxy <-->|"X-Forwarded-User + HTTP/WS"| Server
    Server --> Auth
    Server --> SM
    SM -->|"mode == 'host' (wheel/sudo/gotty-host)"| HostPTY
    SM -->|"mode == plugin.id"| Reg
    Reg -->|"run -d --init + exec -it"| Sandbox
    Reg -->|"run -d --init + exec -it"| KdeNeon
```

---

## 1. Multi-Session Lifecycle & `SessionManager`

In upstream GoTTY, closing or reloading the browser tab closes the WebSocket and terminates the child process. Here, sessions are tracked by [`SessionManager`](../server/session_manager.go):

- **Detached Persistence**: Sessions remain running on the server when all browser clients disconnect.
- **1MB Circular Ring Buffer**: Each session has a thread-safe 1MB [`CircularBuffer`](../server/ring_buffer.go) that stores recent PTY output. When a browser reconnects (or a second window attaches to the same `session_id`), the server writes the buffered output to the client before streaming live PTY data.
- **Multi-Client Attachment**: Multiple WebSocket clients can attach to the same `session_id` concurrently and receive the same output stream and resize events.
- **Idle Reap Timer**: When the last client detaches from a session, a timer starts based on the user's configured `reap_timeout` (`never`, `1h`, `2h`, `8h`, `24h` in `~/.gotty/config.yaml`). If a client reattaches before the timer expires, the timer is cancelled.

---

## 2. Execution Backends: Declarative Container Plugins vs. `host`

At startup, [`PluginRegistry`](../server/plugin_registry.go) discovers `*/plugin.yaml` manifests from `--plugins-dir` (defaulting to `./plugins` if present, then `/usr/local/share/gotty/plugins`). Adding or customizing a container environment requires no Go or Svelte rebuilds.

### Persistent Singleton Container Plugins (`sandbox`, `kdeneon`, ...)
- **Two Built-in Plugins**:
  - [`plugins/container-sandbox`](../plugins/container-sandbox/plugin.yaml) (`id: "sandbox"`, `gotty-sandbox:latest`, `2g` RAM / `2` CPUs / `512` PIDs / `256m` shm): Lightweight Ubuntu CLI/development environment.
  - [`plugins/container-kdeneon`](../plugins/container-kdeneon/plugin.yaml) (`id: "kdeneon"`, `gotty-kdeneon:latest`, `8g` RAM / `4` CPUs / `4096` PIDs / `2g` shm, `/dev/dri`): Headless KDE Plasma 6 Wayland desktop (`kwin_wayland --virtual` + `startplasma-wayland` + PipeWire) with `webshine_host_agent`.
- **Spawn-Once, `exec`-Thereafter Lifecycle**:
  - Each `(username, plugin.ID)` pair maps to a deterministic singleton container named `gotty-<plugin_id>-<username>`. Multiple plugin containers can run side-by-side for the same user without socket collisions (`/tmp` and `XDG_RUNTIME_DIR=/tmp/xdg-runtime-<uid>` are isolated per container via `--tmpfs /tmp:rw,exec,nosuid,nodev,mode=1777`).
  - Guarded by a per-`(username, plugin.ID)` mutex, `EnsureContainerRunning` inspects the container and, if not running, starts it in the background (`<runtime> run -d --init --name gotty-<id>-<user> ... <image> sleep infinity`), where `gotty-entrypoint.sh` executes `/usr/local/bin/gotty-init-*` once and writes `/tmp/gotty-session.env`.
  - Every terminal tab attaches an interactive login shell via `<runtime> exec -it -u <uid>:<gid> -w <home> ... gotty-<id>-<user> <shell> -l`, sourcing `/etc/profile.d/gotty-session.sh` and `/tmp/gotty-session.env`.
  - Closing a terminal tab (`ContainerSlave.Close`) or restarting `gotty.service` terminates only the `exec` shell PTY; the underlying `gotty-<id>-<user>` container remains running until explicitly stopped (`POST /api/containers/:id/stop`) or reset (`POST /api/containers/:id/restart`).
- **Privilege Enforcement**: Users who are not members of `wheel`, `sudo`, or `gotty-host` (or `--host-groups`) cannot open `host` sessions and automatically fall back to the default enabled container plugin (`sandbox`).

### Host Shell (`host`)
- Available only to users who belong to `wheel`, `sudo`, or `gotty-host` (or `UID 0`).
- Opens a native host PTY and drops process credentials via `syscall.Credential{Uid, Gid, Groups}` to the resolved Linux user account.
- Sets `HOME`, `USER`, `LOGNAME`, `SHELL`, and—if `/run/user/<uid>` exists—`XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS`.

---

## 3. File Transfers (`godl` & Multipart Upload)

### Browser Downloads via `godl` (OSC 7777)
The [`godl`](../cmd/godl/main.go) binary sends files from a terminal session to the browser over the existing terminal WebSocket using OSC 7777 escape sequences:

- **Single Frame (files ≤ 512KB)**:
  `\x1b]7777;download;filename=<base64>;size=<bytes>;data=<base64>\x07`
- **Chunked Frames (files > 512KB)**:
  `\x1b]7777;download;id=<hex>;chunk=<seq>;total=<n>;filename=<base64>;size=<bytes>;data=<base64>\x07`

In the browser, [`Osc7777Receiver`](../js/src/osc7777.ts) registers an xterm.js OSC `7777` handler, reassembles the chunks (up to 100MB, with a 60-second timeout for incomplete transfers), creates a `Blob`, and triggers a file download.

### File Uploads (`POST /api/sessions/:id/upload`)
Dragging files onto the terminal or using the top-bar upload button sends a `multipart/form-data` request (up to 512MB):

1. The server inspects `/proc/<pid>/cwd` of that tab's `exec` or host shell process (checking active child processes first, falling back to container PID) to find the current working directory.
2. For container sessions, `isSafeUploadDir` verifies via `filepath.EvalSymlinks` that the directory is inside the user's home directory.
3. [`writeUploadedFileInDir`](../server/api_handlers.go) opens the target directory using Go's `os.OpenRoot` API and `O_NOFOLLOW` to prevent symlink or path traversal outside the target directory, writes the file, and sets ownership (`chown`) to the user's UID and GID.
4. If the shell working directory cannot be resolved or written to, the server writes the file to `/home/<username>/`.

---

## 4. Local Web Preview Proxy (`server/preview.go`)

[`PreviewManager`](../server/preview.go) provides an HTTP, HTTPS, and WebSocket reverse proxy for testing web services running on the remote machine:

- **Startup Interface Introspection**: When the server starts, `discoverPreviewEndpoints()` queries `net.Interfaces()` and records `localhost` (`127.0.0.1`) along with active non-loopback private IPv4 addresses (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`).
- **Active Container Network Namespace Resolution**: When multiple plugin containers run simultaneously, `SessionManager.ResolveSandboxContainerPID` selects the user's most-recently-active container session so loopback previews target the expected container namespace.
- **Privilege Scoping**: Users with host access (`IsHostAccess == true`) can preview `localhost` or any local/private IP on the machine. Container-only users (`IsHostAccess == false`) only receive `localhost` in `GET /api/preview` and are blocked from proxying to non-loopback LAN addresses. External public IPs and link-local cloud metadata addresses (`169.254.169.254`) are rejected for all users.
- **Subresource Routing**: Requests to `/preview/[http|https/]<host>:<port>/...` set an `HttpOnly` cookie (`gotty_preview_target`). If a previewed application requests a root-relative path (such as `/assets/app.js`) that does not match a GoTTY control-plane route (`/api/sessions`, `/api/containers`, `/api/user`, `/ws`), `tryPreviewFallback` routes the request to the active preview target using the `Referer` header or the cookie.

---

## 5. Frontend Structure (`js/src/`)

The browser UI is built with Svelte 5, Vite, Tailwind CSS, and `@xterm/xterm`:
- [`App.svelte`](../js/src/App.svelte): Manages open tabs, container lifecycle actions (`stopContainer`, `restartContainer`), keyboard shortcuts (`Alt+T`, `Alt+W`), file upload input, and toast notifications.
- [`TopBar.svelte`](../js/src/components/TopBar.svelte), [`TabList.svelte`](../js/src/components/TabList.svelte), [`TabItem.svelte`](../js/src/components/TabItem.svelte), [`NewTabButton.svelte`](../js/src/components/NewTabButton.svelte): Renders the tab strip (`Monitor`, `Box`, and `Shield` icons), inline tab renaming, live `GET /api/containers` running status dots, and inline container Stop/Reset buttons.
- [`PreviewButton.svelte`](../js/src/components/PreviewButton.svelte): Queries `/api/preview` for introspected interfaces and opens `./preview/<host>:<port>/` in a new tab.
- [`XtermInstance.svelte`](../js/src/components/XtermInstance.svelte): Mounts each tab's xterm.js instance, manages the WebSocket connection, handles drag-and-drop uploads, and wires clipboard shortcuts.
- [`SettingsDrawer.svelte`](../js/src/components/SettingsDrawer.svelte) & [`fonts.ts`](../js/src/fonts.ts): Reads and updates `~/.gotty/config.yaml` via `/api/user/config`, dynamically populates default shell environments from registered plugins, and detects available monospace fonts.
