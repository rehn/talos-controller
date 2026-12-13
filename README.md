<p align="center"><img src="docs/assets/logo.svg" width="96" alt="Talos Controller logo"></p>

# Talos Controller

A small self-hosted web app for supervising and maintaining a [Talos Linux](https://www.talos.dev) cluster.
Go backend, Next.js frontend, shipped as **one Docker image** that runs comfortably on a Raspberry Pi (arm64). The app itself is ~25 MB; the bundled `talosctl` (used for Kubernetes upgrades) adds ~110 MB (~30 MB compressed).

**Documentation:** see [docs/](docs/README.md) for installation and how to use every page.

## Features

| Area | What you get |
|---|---|
| **Dashboard** | Cluster status, node readiness, Talos/Kubernetes versions, etcd quorum, pod health and 8 health checks (Talos API reachability, node Ready, version skew, etcd, Talos services, memory pressure, disk usage, workloads) |
| **Nodes** | CPU load, memory, uptime per node. Detail page with Talos services (restart), service logs, kernel log (dmesg), filesystem usage, installer image and redacted machine config. Reboot and shutdown with type-to-confirm. **Remove a node** from the cluster (graceful reset, etcd leave, disk wipe, Kubernetes node deleted) with safety checks for etcd quorum and endpoints |
| **Workloads** | Crash-looping / pending / failed / not-ready pods, deployments/statefulsets/daemonsets missing replicas, warning events from the last 2 h |
| **Kubernetes** | Browser per namespace: pods with CPU/memory usage (metrics-server) and logs, deployments, services, Gateway API HTTPRoutes, ConfigMaps and Secrets (keys and sizes only, never values). With `K8S_WRITE=true`: delete, edit as YAML (deployments, services, ConfigMaps, HTTPRoutes), scale and restart deployments, and a shell into pods. Every write is audit-logged |
| **etcd** | Members, leader, DB size, fault tolerance, alarms |
| **Upgrades** | Latest Talos and Kubernetes releases from GitHub, a *recommended next* version (one minor at a time), and a **rolling Talos upgrade**: control planes first, one node at a time, preflight checks, waits for reboot + correct version + node Ready + etcd healthy before moving on. Each node keeps its own installer image (Image Factory schematic / extensions, Secure Boot), only the tag changes. When a node fails, the job log explains why (boot disk, Secure Boot state, kernel log) |
| **Config patches** | Strategic-merge or JSON6902 patches against a whole role (all control planes / all workers / all nodes) or picked nodes. **Dry run with diff** is required, then a **rolling apply**: dry run on every target first (nothing is applied if one fails), then one node at a time, control planes first, waiting for reboot, node Ready and etcd health before the next |
| **Config drift** | Compares the live, secret-redacted machine configs of nodes with the same role and highlights settings that differ from the majority. Per-node settings (hostname, addresses, install disk…) are hidden by default. One click turns an outlier into a prefilled patch for just that node |
| **Alerts** | Background checks every minute: node down or NotReady, etcd, Talos services, disk, memory and workloads. Notifies via **push notifications** (phone or desktop, no extra app), **ntfy** and **email** after a problem has lasted 2 minutes, and again when it is resolved. Automatically silent for nodes that a reboot, shutdown, upgrade or rollout takes down on purpose |
| **Jobs** | Background jobs (upgrades, config rollouts, reboots, shutdowns) with live logs, cancel, and persisted history |
| **Settings** | Upload/paste the talosconfig, pick a context, override endpoints and nodes, optional kubeconfig, test the connection. The app starts without any config and sends you here first |

Kubernetes upgrades run the bundled `talosctl upgrade-k8s` as a background job (dry run first, then the real upgrade). That flow touches every control plane component, the kubelets and the bootstrap manifests, so the app uses `talosctl`'s own implementation instead of reimplementing it.

## Architecture

```
browser ──► :8080  Go binary (talos-controller)
                    ├─ /           static Next.js export (embedded)
                    ├─ /api/*      JSON API, cookie session auth
                    ├─ Talos gRPC  (siderolabs/talos/pkg/machinery client)  ─► nodes :50000
                    └─ Kubernetes  (client-go)                              ─► API server :6443
```

```
backend/
  main.go                  entrypoint, embeds web/dist
  internal/auth            single-admin login, HMAC-signed session cookie, lockout
  internal/cluster         Talos + Kubernetes logic: nodes, services, logs, etcd,
                           health checks, workloads, config patching, rolling upgrades
  internal/jobs            background jobs + log history (DATA_DIR/jobs.json)
  internal/alerts          background health evaluation, push/ntfy/email notifications, silences
  internal/releases        GitHub release checks (cached 1 h)
  internal/api             HTTP routes
frontend/
  app/                     pages: dashboard, nodes, node, workloads, kubernetes, etcd, upgrades,
                           config, drift, alerts, jobs, settings, login
  components/, lib/        UI primitives, API client + types, polling hook
```

## Deploy with Docker Compose

The image is published on Docker Hub as [`rehn/talos-controller`](https://hub.docker.com/r/rehn/talos-controller) for `linux/arm64` (e.g. a Raspberry Pi with a 64-bit OS) and `linux/amd64`.

Create a directory with this `docker-compose.yml`:

```yaml
services:
  talos-controller:
    image: rehn/talos-controller:latest   # or pin a minor version, e.g. :0.4
    container_name: talos-controller
    restart: unless-stopped
    user: "1000:1000"                     # your user on the host: id -u / id -g
    ports:
      - "8080:8080"
    environment:
      ADMIN_USER: admin
      ADMIN_PASSWORD: ${ADMIN_PASSWORD}
      SESSION_SECRET: ${SESSION_SECRET}
      TZ: Europe/Stockholm
    volumes:
      - ./data:/data                      # settings, uploaded configs, job history
    mem_limit: 256m
```

Put the secrets in a `.env` file next to it and start the container:

```bash
echo "ADMIN_PASSWORD=choose-a-strong-password" > .env
echo "SESSION_SECRET=$(openssl rand -hex 32)" >> .env
mkdir -p data          # before the first start, so it is owned by you and not by root
docker compose up -d
```

Open `http://<host>:8080`, log in and go to **Settings**: paste or upload your talosconfig, choose the context and set the endpoints (control plane IPs or VIP). Everything is stored in `./data` (mode 600).

### Common additions

```yaml
    environment:
      # ...
      ADMIN_PASSWORD_BCRYPT: ${ADMIN_PASSWORD_BCRYPT}  # instead of ADMIN_PASSWORD; write every $ as $$ in .env
      K8S_WRITE: "true"                   # delete/edit/scale/restart/shell in the Kubernetes browser
      GITHUB_TOKEN: ${GITHUB_TOKEN}       # optional, raises the GitHub API rate limit
    volumes:
      - ./data:/data
      # Mount the configs instead of uploading them on Settings (an upload takes precedence)
      - ~/.talos/config:/config/talosconfig:ro
      - ~/.kube/config:/config/kubeconfig:ro   # optional, otherwise fetched through the Talos API
```

Behind a reverse proxy with HTTPS: drop `ports:`, put the container on the proxy's Docker network, set `COOKIE_SECURE: "true"`, and make sure the proxy passes WebSocket upgrades (used by the pod shell). See [Behind a reverse proxy](docs/configuration.md#behind-a-reverse-proxy).

### Updating

```bash
docker compose pull && docker compose up -d
```

The running version is shown at the bottom of the sidebar and at `/api/version`. Tags: `latest` (newest release), `X.Y` (newest patch of that minor) and `X.Y.Z`.

### Building from source

The repository's own `docker-compose.yml` builds the image locally unless `IMAGE` is set in `.env`:

```bash
git clone https://github.com/rehn/talos-controller.git && cd talos-controller
mkdir -p data
cp .env.example .env
sed -i "s/^SESSION_SECRET=.*/SESSION_SECRET=$(openssl rand -hex 32)/" .env
nano .env            # set ADMIN_PASSWORD (or ADMIN_PASSWORD_BCRYPT), PUID/PGID = `id -u` / `id -g`

docker compose up -d --build
```

To run the published image with that compose file instead, add `IMAGE=rehn/talos-controller:latest` to `.env` and run `docker compose pull && docker compose up -d --no-build`. Configs can be mounted by setting `TALOSCONFIG_FILE` / `KUBECONFIG_FILE` in `.env`.

The first build on a Pi 4 takes a while (npm install + Next build + Go compile). To build faster on your laptop and copy the image across:

```bash
docker buildx build --platform linux/arm64 -t talos-controller:latest --load .
docker save talos-controller:latest | ssh pi docker load
```

### Talos credentials

- Upgrades, reboots, shutdowns, config patches and fetching the kubeconfig need an **`os:admin`** talosconfig.
- For a dashboard-only deployment, use a read-only one: `talosctl config new --roles os:reader config/talosconfig`. Actions will then fail with a permission error.
- The `endpoints` in the talosconfig must be reachable from the Pi (control plane IPs or a VIP). Nodes are addressed by their Kubernetes `InternalIP`, falling back to the `nodes` list in the talosconfig.

### Environment variables

| Variable | Default | |
|---|---|---|
| `ADMIN_USER` | `admin` | |
| `ADMIN_PASSWORD` / `ADMIN_PASSWORD_BCRYPT` | – | one is required; bcrypt preferred |
| `SESSION_SECRET` | random | set it so sessions survive restarts |
| `SESSION_TTL` | `12h` | |
| `COOKIE_SECURE` | `false` | `true` when behind HTTPS |
| `TALOSCONFIG` | `/config/talosconfig` | optional, the UI upload takes precedence |
| `TALOS_CONTEXT` | current context | |
| `KUBECONFIG` | `/config/kubeconfig` | optional, the UI upload takes precedence |
| `DATA_DIR` | `/data` | settings, uploaded configs, job history |
| `K8S_WRITE` | `false` | `true` enables delete, edit, scale, restart and shell in the Kubernetes browser |
| `GITHUB_TOKEN` | – | optional, raises the GitHub API rate limit |
| `TALOSCTL` | `/usr/local/bin/talosctl` in the image, else `talosctl` from `PATH` | used for Kubernetes upgrades |
| `LISTEN_ADDR` | `:8080` | |
| `DEBUG` | – | verbose logging |

## CI/CD (GitHub Actions → Docker Hub)

`.github/workflows/ci.yml` runs on pull requests, pushes to `main` and version tags:

1. **Backend:** gofmt check, `go vet`, `go test -race`
2. **Frontend:** `npm test` (helper unit tests) and `npm run build` (type check + static export)
3. **Release (tag `vX.Y.Z` only):** after the tests pass, creates a GitHub release with generated notes. The tag must be on `main` and match `vMAJOR.MINOR.PATCH`, otherwise the run fails.
4. **Docker:** multi-arch image (`linux/arm64` + `linux/amd64`) pushed to `docker.io/<DOCKERHUB_USERNAME>/talos-controller` (`rehn/talos-controller` for this repository). Pull requests build without pushing. A release tag pushes `X.Y.Z`, `X.Y` and `latest`. Plain pushes to `main` only run the tests. The version is shown in the UI sidebar and at `/api/version`.

**Releasing:** merge the PR, then tag the merge commit:

```bash
git checkout main && git pull
git tag v0.5.0 && git push origin v0.5.0
```

One-time setup in the GitHub repo (Settings → Secrets and variables → Actions), only needed in a fork:

| Kind | Name | Value |
|---|---|---|
| Variable | `DOCKERHUB_USERNAME` | your Docker Hub user name |
| Secret | `DOCKERHUB_TOKEN` | a Docker Hub access token with Read & Write (hub.docker.com → Account settings → Personal access tokens) |

```bash
gh variable set DOCKERHUB_USERNAME --body "<your-dockerhub-user>"
gh secret set DOCKERHUB_TOKEN          # paste the token when prompted
```

## Security notes

This UI holds admin credentials for your cluster. Keep it on your LAN or behind a VPN / reverse proxy with TLS (then set `COOKIE_SECURE=true`). Login is rate-limited (5 failures per 5 min per IP), the session cookie is `HttpOnly` + `SameSite=Strict`, and mutating API calls require a JSON content type. Machine configs are shown with secrets redacted. Destructive actions (reboot, shutdown, upgrade) need typed confirmation. Write actions in the Kubernetes browser are off unless `K8S_WRITE=true`, every write is logged with the user, and the pod shell WebSocket only accepts same-origin requests.

## Run locally (Mac)

```bash
./start-local.sh          # Docker (needs Docker Desktop)        -> http://localhost:8080
./start-local.sh dev      # Go + Next.js dev server, hot reload   -> http://localhost:3000
./start-local.sh single   # build UI, run Go binary, no Docker    -> http://localhost:8080
./start-local.sh stop     # stop the Docker container
```

A talosconfig file is optional (you can upload it in Settings). To use one anyway, point at it with `-t/--talosconfig`, `-k/--kubeconfig` (or `--no-kubeconfig`) and `-c/--context`, e.g. `./start-local.sh dev -t ~/clusters/home/talosconfig`. The choice is saved in `.env` and reused on the next run and by `docker compose`. Without flags it looks for `./config/talosconfig`, then `~/.talos/config` (same for kubeconfig). The first run creates `.env` with a random session secret and asks for an admin password.

## Development

```bash
# backend (Go 1.26+), against your real cluster
make dev-backend               # uses ~/.talos/config and ~/.kube/config, password "admin"
# frontend on http://localhost:3000, proxies /api to :8080
make dev-frontend
# tests
make test                      # Go
cd frontend && npm test        # UI helpers (node --test, Node 22.18+)
```

Commit `frontend/package-lock.json` after the first `npm install` for reproducible builds.

## Ideas for next steps

- Scheduled etcd snapshots to `DATA_DIR` / S3
- Certificate expiry checks, Image Factory schematic editor
