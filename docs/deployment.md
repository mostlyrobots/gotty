# End-to-End Deployment & Container Plugin Guide

This guide walks through deploying GoTTY from start to finish: building the binaries and container plugin images, provisioning Linux users and groups, configuring the systemd service, and placing [Nginx Proxy Manager (NPM)](https://nginxproxymanager.com/) in front of GoTTY for SSL termination and user authentication.

> [!IMPORTANT]
> **GoTTY is not intended to be exposed directly to the network on its own.**  
> Always deploy an authenticating reverse proxy (such as [Nginx Proxy Manager](https://nginxproxymanager.com/)) in front of GoTTY to handle HTTPS/TLS and user authentication.

---

## 1. Deployment Architecture

```mermaid
flowchart TB
    subgraph Client
        Browser["User Browser"]
    end

    subgraph Host["Linux Host Server"]
        subgraph ProxyContainer["Frontend Proxy (Docker / Podman)"]
            NPM["Nginx Proxy Manager\nPorts 80 / 443"]
        end

        subgraph Systemd["Host Systemd Service"]
            GoTTY["/usr/local/bin/gotty\nListening on 127.0.0.1:8080\n--plugins-dir /usr/local/share/gotty/plugins"]
        end

        Passwd["/etc/passwd & /etc/group"]
        HostShell["Native Host Shell PTY\n(Users in gotty-host / wheel / sudo)"]

        subgraph SingletonContainers["Persistent Singleton User Containers (Docker / Podman)"]
            C1["gotty-sandbox-alice\nImage: gotty-sandbox:latest (2g / 2 CPUs)\nMount: /home/alice:/home/alice"]
            C2["gotty-kdeneon-alice\nImage: gotty-kdeneon:latest (8g / 4 CPUs / /dev/dri)\nPlasma 6 Wayland + Webshine"]
        end
    end

    Browser <-->|"HTTPS + WSS (Port 443)"| NPM
    NPM <-->|"HTTP + WS + X-Forwarded-User"| GoTTY
    GoTTY -->|"Reads"| Passwd
    GoTTY -->|"Mode: host"| HostShell
    GoTTY -->|"Mode: sandbox\n(run -d --init + exec -it)"| C1
    GoTTY -->|"Mode: kdeneon\n(run -d --init + exec -it)"| C2
```

### Why `gotty` Runs on the Host (Systemd) While Managing Singleton Containers
1. **Identity & Privilege Resolution**: `gotty` reads the host's `/etc/passwd` and `/etc/group` to resolve the `X-Forwarded-User` header into a real Linux UID, GID, home directory, and group list.
2. **Singleton Container Plugins (`plugins/*/plugin.yaml`)**: When a user selects a container plugin (`sandbox`, `kdeneon`, etc.), `gotty` ensures `gotty-<plugin_id>-<username>` is running in the background (`docker/podman run -d --init ...`) under `-u <uid>:<gid>` with `/home/<username>:/home/<username>` mounted, and attaches each terminal tab via `docker/podman exec -it ... /bin/bash -l`. Closing tabs leaves the container alive until stopped or reset from the UI dropdown.
3. **Host Shell Spawning**: When a privileged user (a member of `gotty-host`, `wheel`, or `sudo`) opens a `host` tab, `gotty` allocates a host PTY directly and drops privileges to that user's UID and GID.

*(Note: The repository also contains a legacy [`Dockerfile`](../Dockerfile) inherited from upstream GoTTY for running a single standalone GoTTY binary inside an Alpine container, whereas [`plugins/`](../plugins) defines the multi-session container environments.)*

---

## 2. Step-by-Step Installation

### Option A: Automated Setup (`./install.sh`)
Running [`./install.sh`](../install.sh) from the repository root builds the Svelte 5 frontend, compiles `gotty` and `godl`, installs `plugins/*` into `/usr/local/share/gotty/plugins/`, builds enabled plugin container images, and configures `/etc/systemd/system/gotty.service`:
```bash
git clone https://github.com/mostlyrobots/gotty.git
cd gotty
chmod +x ./install.sh
./install.sh
```
*(Optional: Set `GOTTY_PLUGINS=sandbox` to build only specific plugin(s). On machines without `webshine_host_agent`, `container-kdeneon/build.sh` logs a warning and skips cleanly.)*

### Option B: Manual Build & Plugin Setup

#### Step 1: Build the Frontend, Go Binaries, and Install Plugins
Requires Node.js (v20+) and Go (1.24+):
```bash
# 1. Build the Svelte 5 frontend into bindata/static/
cd js
npm install
npm run build
cd ..

# 2. Compile gotty (server) and godl (file download CLI)
CGO_ENABLED=0 go build -o gotty .
CGO_ENABLED=0 go build -o godl ./cmd/godl

# 3. Install binaries and plugin definitions
sudo install -m 0755 gotty /usr/local/bin/gotty
sudo install -m 0755 godl /usr/local/bin/godl
sudo mkdir -p /usr/local/share/gotty/plugins
sudo cp -r plugins/* /usr/local/share/gotty/plugins/
```

#### Step 2: Build the Built-in Plugin Images
GoTTY ships with two declarative plugins under [`plugins/`](../plugins):
- **`plugins/container-sandbox`** (`gotty-sandbox:latest`): Ubuntu LTS CLI/dev environment with dynamic `/etc/passwd` UID registration, passwordless `sudo`, `/etc/profile.d/gotty-session.sh`, and `godl`.
- **`plugins/container-kdeneon`** (`gotty-kdeneon:latest`): KDE Neon Plasma 6 headless Wayland desktop (`kwin_wayland --virtual` + `startplasma-wayland` + PipeWire + `/dev/dri` VA-API) with staged `webshine_host_agent`.

Build the images using each plugin's `build.sh`:
```bash
./plugins/container-sandbox/build.sh
./plugins/container-kdeneon/build.sh
```

> [!TIP]
> To add a new container environment without rebuilding GoTTY, create a new directory `/usr/local/share/gotty/plugins/container-custom/` with a `plugin.yaml`, build its image, and restart `gotty.service`.

---

## 3. Provisioning Linux Users & Groups

GoTTY matches the identity sent by the reverse proxy against `/etc/passwd` and checks `/etc/group` to decide whether the user is allowed to use `host` mode.

### 1. Create the `gotty-host` Group
```bash
sudo groupadd -f gotty-host
```

### 2. Provision a Container-Only User
A standard Linux user who is **not** in `gotty-host`, `wheel`, or `sudo` can only launch enabled container plugins (`sandbox`, `kdeneon`, etc.), and only their `/home/<username>` directory is mounted into the containers:
```bash
# Create user with a home directory and /bin/bash shell, and set their email in the GECOS field:
sudo useradd -m -s /bin/bash -c "Alice Smith,alice@example.com" alice

# Or update the GECOS email on an existing user:
sudo usermod -c "Alice Smith,alice@example.com" alice
```

### 3. Provision a Host-Authorized User (Container Plugins + `host` Mode)
Adding a user to `gotty-host` (or `wheel` / `sudo`) allows them to switch between container plugins and a direct `host` shell in the UI:
```bash
sudo useradd -m -s /bin/bash -c "Admin User,admin@example.com" adminuser
sudo usermod -aG gotty-host adminuser
```

---

## 4. Configuring the `gotty` Systemd Service

Create `/etc/systemd/system/gotty.service`:

```ini
[Unit]
Description=GoTTY Multi-Session Web Terminal
After=network.target podman.service

[Service]
Type=simple
User=root
ExecStart=/usr/local/bin/gotty \
  --address 127.0.0.1 \
  --port 8080 \
  --permit-write \
  --proxy-auth \
  --container-runtime podman \
  --plugins-dir /usr/local/share/gotty/plugins \
  /bin/bash
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```
*(If using Docker instead of Podman, replace `podman.service` with `docker.service` and `--container-runtime podman` with `--container-runtime docker`.)*

### Binding `--address` When Nginx Proxy Manager Runs in a Container
- **If NPM runs on the host network (`network_mode: host`)**: Keep `--address 127.0.0.1`.
- **If NPM runs in a bridged Docker or Podman container**: `127.0.0.1` inside the NPM container refers to the NPM container itself, not the host. Bind GoTTY to both `127.0.0.1` and your host's container bridge IP (for example, `docker0` or `podman0`):
  ```bash
  # Find your host's container bridge IP (for example 172.17.0.1 on docker0 or 10.88.0.1 on podman0):
  ip -4 addr show
  ```
  Then pass both addresses separated by a comma in `ExecStart`:
  ```text
  --address 127.0.0.1,10.88.0.1
  ```

Enable and start the service:
```bash
sudo systemctl daemon-reload
sudo systemctl enable --now gotty
sudo systemctl status gotty
```

---

## 5. Deploying & Configuring [Nginx Proxy Manager (NPM)](https://nginxproxymanager.com/)

### 1. Example `docker-compose.yml` for Nginx Proxy Manager
If you do not already have [Nginx Proxy Manager](https://nginxproxymanager.com/) running, you can deploy it with Docker Compose:

```yaml
services:
  npm:
    image: 'jc21/nginx-proxy-manager:latest'
    restart: unless-stopped
    ports:
      - '80:80'
      - '81:81'
      - '443:443'
    volumes:
      - ./data:/data
      - ./letsencrypt:/etc/letsencrypt
```

Start NPM with `docker compose up -d` and open the admin UI on port `81`.

### 2. Create an Access List in NPM
1. In Nginx Proxy Manager, go to **Access Lists** → **Add Access List**.
2. Give it a name (e.g., `GoTTY Users`).
3. Under the **Authorization** tab, add the usernames (or emails) and passwords of your users.
   - Each username/email entered here will be placed into the Nginx `$remote_user` variable after authentication and must match either a Linux username or a GECOS email in `/etc/passwd` on the GoTTY host.
4. Click **Save**.

### 3. Create the Proxy Host in NPM
1. Go to **Hosts** → **Proxy Hosts** → **Add Proxy Host**.
2. **Details Tab**:
   - **Domain Names**: `terminal.example.com`
   - **Scheme**: `http`
   - **Forward Hostname / IP**: `127.0.0.1` (if NPM uses host networking) or the host bridge IP (e.g., `172.17.0.1` / `10.88.0.1`)
   - **Forward Port**: `8080`
   - **Block Common Exploits**: Enabled
   - **Websockets Support**: **Enabled** (Required for terminal streaming)
   - **Access List**: Select the `GoTTY Users` Access List created above
3. **SSL Tab**:
   - Select **Request a new SSL Certificate** (or choose an existing certificate).
   - Enable **Force SSL** and **HTTP/2 Support**.
4. **Advanced Tab**:
   Paste the following into **Custom Nginx Configuration** so NPM forwards the authenticated identity and host headers to GoTTY and permits large file uploads:
   ```nginx
   proxy_set_header Host $host;
   proxy_set_header X-Forwarded-Host $host;
   proxy_set_header X-Forwarded-Proto $scheme;
   proxy_set_header X-Forwarded-User $remote_user;
   client_max_body_size 512M;
   ```
   *(If you use Authelia, Authentik, or OAuth2 Proxy with NPM instead of an NPM Basic Auth Access List, ensure your auth snippet sets `X-Forwarded-User` or `X-Auth-Request-Email` from the upstream auth response.)*
5. Click **Save**.

---

## 6. Verifying the Deployment

### 1. Local Header & Plugin Registry Test
Before testing through the browser, verify that `gotty` resolves your `/etc/passwd` user and discovers registered container plugins on loopback:
```bash
# Should return 200 OK with discovered plugins and running status for alice:
curl -i -H "X-Forwarded-User: alice@example.com" http://127.0.0.1:8080/api/containers

# Should return 403 Forbidden when no header or an unmapped user is sent:
curl -i http://127.0.0.1:8080/api/sessions
```

### 2. Inspect Active Singleton Containers
Open `https://terminal.example.com` in your browser, spawn a `Sandbox Shell` or `KDE Neon Desktop` tab, and verify the persistent singleton container:
```bash
# Docker:
sudo docker ps --filter "name=gotty-"

# Podman:
sudo podman ps --filter "name=gotty-"
```
Each `(plugin_id, username)` runs as a persistent container named `gotty-<plugin_id>-<username>` (e.g. `gotty-sandbox-alice`, `gotty-kdeneon-alice`) and remains running across tab closes until stopped from the UI dropdown or `POST /api/containers/:id/stop`.

### 3. View Server Logs
```bash
sudo journalctl -u gotty -f
```
