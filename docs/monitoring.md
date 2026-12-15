# Monitoring

## Dashboard

The dashboard refreshes every 20 seconds (click **Refresh** to force it). The badge next to the cluster name is the worst result of all health checks: **Healthy**, **Degraded** or **Failing**.

The tiles show nodes ready, Talos and Kubernetes versions, etcd members and pods. Click **upgrades** or **need attention** to jump to the relevant page.

### Health checks

| Check | Warns when | Fails when |
|---|---|---|
| Talos API reachable | – | A node does not answer on the Talos API |
| Kubernetes nodes Ready | Kubernetes API unavailable | A node is NotReady or cordoned |
| Consistent versions | Nodes run different Talos or kubelet versions (normal during an upgrade) | – |
| etcd quorum | A member is unhealthy but quorum holds, alarms are active, no leader, or member count ≠ control plane count | Fewer healthy members than quorum needs |
| Talos services healthy | – | A Talos service is not Running/Finished, or reports unhealthy |
| Memory pressure | A node has less than 10% memory available | – |
| Disk usage | `/var` or `/system/state` is ≥ 85% full | ≥ 95% full |
| Workloads | Problem pods or controllers missing replicas | A problem pod in `kube-system` |

Each failing check lists the affected nodes, services or pods.

## Nodes

**Nodes** lists every node with role, status, Talos and kubelet versions, CPU load (1-minute load / cores), memory and uptime. Status is:

- **Ready** – Kubernetes reports the node Ready and the Talos API answers
- **Ready, cordoned** – Ready but unschedulable
- **NotReady** – Kubernetes reports it NotReady
- **Unreachable** – the Talos API did not answer (the error is shown below)
- **Talos only** – answers on the Talos API but isn't registered in Kubernetes

Click a node to open its detail page.

### Node detail

| Tab | What you can do |
|---|---|
| **Overview** | Versions, load, memory, uptime, installer image, and usage of every filesystem |
| **Services** | All Talos services with state and health. **Logs** opens the service log; **Restart** restarts the service (restarting `etcd` or `apid` briefly affects cluster access) |
| **Logs** | The last 100–3000 lines of any Talos service (`kubelet`, `etcd`, `containerd`, `apid`, …). Tick **auto-refresh** to reload every 5 seconds |
| **Kernel log** | The last 500 lines of `dmesg` |
| **Config** | The node's active machine config with secrets redacted. **Patch…** opens [Config patches](config-patches.md) for this node |

Buttons at the top:

- **Upgrade** – opens [Upgrades](upgrades.md) with only this node selected.
- **Reboot** – type the node name to confirm. The reboot runs as a [job](jobs.md) that waits up to 20 minutes for the node to come back. Pods on the node are interrupted; on a control plane node make sure etcd keeps quorum without it.
- **Shut down** – type the node name to confirm. Talos cordons and drains the node and powers it off; the [job](jobs.md) finishes once the Talos API stops answering (up to 15 minutes). The node stays off until it is powered on again outside this UI.
- **Remove…** – takes the node out of the cluster for good. The dialog first checks whether removal is safe and lists what blocks it or what to be aware of (see below). Choose what the machine does afterwards and type the node name to confirm. The [job](jobs.md):
  1. Resets the node gracefully: Talos cordons and drains it and, on a control plane, removes it from etcd.
  2. **Wipes every disk in the machine**, including data disks (e.g. Longhorn or Ceph). This can't be undone.
  3. Waits until the node has left etcd (control planes, up to 20 minutes) and its Talos API stops answering (up to 20 minutes).
  4. Deletes the Kubernetes node object.

  **Reboot** restarts the machine afterwards; since its system disk is wiped it only comes back (in maintenance mode, ready to be added again) if it has other boot media such as an ISO, USB stick or PXE. **Power off** leaves it off.

  A node that doesn't answer the Talos API (dead, hung or with a broken config) can't be drained or wiped, so removal only cleans up after it: on a control plane the job removes its etcd member through another control plane, then it deletes the Kubernetes node object so its pods are rescheduled elsewhere. The machine itself is untouched. Keep it powered off, or wipe it or boot it into maintenance mode before it starts again; with its old config it would rejoin the cluster.

  Removal is refused when it is the last etcd member, when another etcd member is unhealthy or etcd has alarms, when the Kubernetes API endpoint points at the node, or when it is the app's only Talos endpoint. You are warned when etcd loses fault tolerance (e.g. 3 → 2 control planes), when it is the last worker, when other nodes are not Ready, and when the node is one of the app's Talos endpoints (remove it in Settings afterwards).

### Adding a node

**Add node** on the Nodes page scans a machine that has booted Talos without a config (ISO, USB, PXE or a Raspberry Pi SD image) and waits in maintenance mode. Enter the IP shown on its console and click **Scan** to see its Talos version, architecture, Secure Boot state, network interfaces with MAC addresses and disks. Use the MAC address to add a DHCP reservation before the node is configured.

Then pick a **template worker**, a **hostname** and the **install disk**, and click **Preview config**. The new config is cloned from the template's live config, so the node gets the same cluster secrets and settings without you keeping `worker.yaml` or a secrets bundle around:

- **Changed:** hostname, install disk and installer image. The image uses the Image Factory schematic the template runs (same extensions and board overlay) at the cluster's Talos version, as a Secure Boot installer if the new machine boots with Secure Boot.
- **Left out:** the template's own network settings (static interface addresses, `HostnameConfig`, `LinkConfig`, bonds, VLANs, VIPs and so on) and its `certSANs`. The new node gets its address over DHCP.
- **Kept:** everything else, including volume documents. Those select disks by expression, so they are created on the new machine's matching disks; the preview points them out.

Both config styles are handled: `machine.install` and `machine.network.hostname`, and the Talos 1.12+/1.14 `HostnameConfig` and `UnattendedInstallConfig` documents. The preview lists every setting that differs from the template and shows the full config with secrets redacted. The template must be a worker with the same architecture as the new machine. Only workers can be added for now.

Scanning and previewing only read. **Add *hostname* to the cluster** (type the hostname to confirm) rebuilds and rechecks the plan, sends the config to the machine and starts a job that follows it while it wipes the install disk, installs Talos, reboots, registers in Kubernetes and becomes Ready. This usually takes a few minutes, longer on SD cards; the job gives up after 30 minutes. If the node comes up with a different IP than the one you scanned, the job says so: add a DHCP reservation for its MAC address. Alerts for the new node are held back while the job runs.

Maintenance mode has no authentication and a self-signed certificate, so the app can't verify which machine answers on that IP. Only add nodes on a network you trust.

## Workloads

Covers all namespaces:

- **Problem pods** – pods that are `CrashLoopBackOff`, `ImagePullBackOff`/`ErrImagePull`, have container config errors, have been `Pending` for more than 5 minutes (with the scheduler's reason if unschedulable), are `Failed`, or have been running but NotReady for more than 5 minutes.
- **Controllers** – Deployments, StatefulSets and DaemonSets with fewer ready replicas than desired. Tick **show healthy** to see all of them.
- **Recent warning events** – Kubernetes warning events from the last 2 hours (at most 100).

## Kubernetes browser

The **Kubernetes** page is a browser for cluster resources. Pick a namespace (or all) and filter by name. Tabs:

- **Pods**: status, ready containers, restarts, node, age and live **CPU / memory** per pod (against its limit, or request if no limit is set). Usage comes from metrics-server; without it the columns show `–` and a notice appears. **Logs** opens a viewer with container picker, last 100–3000 lines, previous container and auto-refresh.
- **Deployments**: ready / up-to-date / available replicas and images.
- **Services**: type, cluster IP, external IPs, ports and selector.
- **HTTPRoutes**: Gateway API routes with hostnames, gateways, path → backend rules and whether they are accepted. Empty if the Gateway API CRDs are not installed.
- **ConfigMaps**: keys with sizes; **View** shows the values.
- **Secrets**: key names, type and sizes only. Values are never sent to the browser.

### Write actions

With `K8S_WRITE=true` (see [Configuration](configuration.md#environment-variables)) each row gets action buttons. Without it the page is read-only.

| Resource | Actions |
|---|---|
| Pods | **Delete**, **Shell** (interactive shell in a container of your choice) |
| Deployments | **Edit**, **Scale**, **Restart** (rollout restart), **Delete** |
| Services, HTTPRoutes, ConfigMaps | **Edit**, **Delete** |
| Secrets | **Delete** only. They can't be edited, since their values are never sent to the browser |

**Edit** opens the resource as YAML. Name and namespace can't be changed, and if someone else changed the resource since you opened it, saving is rejected instead of overwriting their change; reopen and edit again. Deletes ask for confirmation. Every write is logged with the user in the container log.

## etcd

Shows each member with leader/learner flags, health, database size (in use vs. allocated) and raft index, plus:

- **Fault tolerance** – how many members can fail right now without losing quorum.
- **Alarms** – active etcd alarms such as `NOSPACE`.

With a single control plane node you get a warning: take regular snapshots with `talosctl etcd snapshot`.
