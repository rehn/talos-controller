# Troubleshooting

## "No talosconfig configured yet" / redirected to Settings

No talosconfig has been uploaded and none is mounted. Add one on **Settings**.

## "context … has no endpoints"

The selected talosconfig context has no `endpoints`. Enter your control plane IP(s) under **Settings → Context & endpoints**.

## An endpoint test fails on Settings

- `connection refused` / `i/o timeout` – the host can't reach the node on port 50000. Check the IP, firewalls and that the container's network can reach your LAN/VPN.
- `certificate signed by unknown authority` / `x509` errors – the talosconfig belongs to a different cluster, or the endpoint is another cluster's node.
- `permission denied` – the talosconfig's role doesn't allow the call. See [Credentials](configuration.md#credentials).

## "Kubernetes unavailable"

Kubernetes data (Ready status, workloads, node list) is missing while Talos data works.

- Without an uploaded or mounted kubeconfig, it is fetched through the Talos API, which needs an `os:admin` talosconfig. Upload a kubeconfig on Settings otherwise.
- The kubeconfig's server address must be reachable from the container (port 6443).

## A node shows "Unreachable"

The node didn't answer the Talos API within a few seconds: it may be down, rebooting, or its IP (the Kubernetes InternalIP) isn't reachable from the container.

## Settings are lost after restart / "saving … is DATA_DIR writable?"

The data directory is not writable by the container user. Create it before starting and run the container with `user: "<your uid>:<your gid>"`, or `chown 65532:65532` it. See [Data directory](configuration.md#data-directory).

## Logged out after every restart

Set `SESSION_SECRET` to a fixed value (`openssl rand -hex 32`).

## "too many failed attempts"

Five failed logins from the same IP within 5 minutes lock that IP out for a few minutes. Wait and try again.

## "Could not check GitHub for releases"

The host can't reach `api.github.com`, or the anonymous rate limit was hit. Everything else keeps working; set `GITHUB_TOKEN` to raise the limit.

## "another job of this kind is already running"

An upgrade or config rollout is still running. Wait for it or cancel it on **Jobs**.

## An upgrade stopped with "came back on vX, expected vY"

The new version was installed but the node booted the old one again. Common causes are an install disk that isn't the one the node boots from, an installer the firmware won't boot (e.g. a non-Secure Boot installer on a Secure Boot node), or a bootloader fallback. The job log lists the install disk, the boot disk, the Secure Boot state and the kernel log lines to compare; also check the installer image shown for the node on **Upgrades**.

## An upgrade stopped with "upgrade sequence ended without a reboot"

Talos aborted the upgrade before rebooting, so the node is still on the old version. The kernel log lines below the error in the job log say why; a failed installer pull or a wrong image are the usual causes.

## No Edit / Delete / Shell buttons on the Kubernetes page

Write actions are disabled by default. Set `K8S_WRITE=true` on the container and restart it.

## The pod shell doesn't connect

The shell uses a WebSocket. Behind a reverse proxy, WebSocket upgrades must be passed through and the `Host` header kept. See [Behind a reverse proxy](configuration.md#behind-a-reverse-proxy). The container also needs a shell (`sh`); distroless images don't have one.

## Container logs

```bash
docker logs -f talos-controller
```

Set `DEBUG=1` for more detail.
