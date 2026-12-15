# Alerts

Talos Controller checks the cluster every minute in the background, also when nobody has the UI open, and notifies you through **push notifications**, **ntfy** and/or **email** when something stays wrong, and again when it recovers.

## What is alerted

Each problem is its own alert, so a second node going down is a new notification and you get a *Resolved* message per node.

| Alert | Severity |
|---|---|
| Node unreachable over the Talos API | fail |
| Node NotReady in Kubernetes | fail |
| Kubernetes API unavailable | fail |
| etcd member unhealthy, etcd lost quorum, etcd alarm, etcd members unreadable | fail |
| Talos service not running or unhealthy (per node and service) | fail |
| Filesystem above 85% (fail above 95%) | warn / fail |
| Node below 10% free memory | warn |
| Problem pods and controllers missing replicas (see [Workloads](monitoring.md#workloads)) | warn (fail in `kube-system`) |
| The cluster can't be reached at all | fail |

Mixed versions and cordoned nodes are shown on the dashboard but not alerted. Problems on a node that is down (its services, its etcd member) are covered by the *node unreachable* alert instead of alerting separately.

## When you are notified

- A problem must last **2 minutes** (configurable, 1–60) before it is notified, so a short blip stays quiet.
- When it goes away you get a **Resolved** message with how long it lasted.
- Each alert is notified once; there are no reminders while it lasts.
- If the Kubernetes API or the whole cluster can't be reached, alerts that depend on it are kept as they are instead of being reported as resolved.
- Alerts survive a restart of the container, so a restart doesn't notify the same problem again.
- A notification that can't be delivered is retried every minute for up to an hour.

## Silences

Alerts are held back automatically while a [job](jobs.md) takes nodes down on purpose:

- **Reboot**, **shut down**, **add node** and **remove node** silence the node they work on while the job runs.
- **Rolling Talos upgrades**, **config rollouts** and **Kubernetes upgrades** silence all alerts while they run.
- A node that was **shut down** from the UI stays silenced until it is healthy again, since it is off on purpose.

The 2-minute delay starts again when a silence ends, so a node that is still settling after a reboot doesn't alert straight away. If it is still down 2 minutes after the job, you are notified.

On the **Alerts** page you can silence a single alert for 1 or 24 hours, and remove silences.

## Setting up notifications

Open **Settings** in the sidebar and turn on push notifications on your devices, and/or fill in **Notifications**. **Save and send test** saves and sends a test message to every configured channel. Until a channel is configured, alerts are only shown on the page.

### Push notifications

Talos Controller can send Web Push notifications straight to your phone or computer, without any app or service of your own. The push message goes from Talos Controller through Apple's, Google's or Mozilla's push service to the device, so **the phone gets alerts anywhere, without being able to reach Talos Controller**. It only needs to reach it to open the app when you tap a notification (e.g. on your home network or over VPN). Talos Controller itself needs outbound HTTPS to the internet.

Requirements:

- Talos Controller must be opened over **HTTPS with a certificate the device trusts**, e.g. behind a [reverse proxy](configuration.md#behind-a-reverse-proxy) with a Let's Encrypt certificate. Browsers don't allow push over plain HTTP or with a self-signed certificate. The certificate can come from a DNS challenge, so nothing has to be exposed to the internet.
- **iPhone/iPad**: iOS 16.4 or later. Open the app in Safari, choose *Share → Add to Home Screen*, open it from the home screen and log in there. Push can only be turned on from the home screen app.
- **Android, desktop**: works in Chrome, Edge and Firefox directly; installing the app is optional.

On each device, open **Settings** and tap **Enable on this device**. The device shows up in the list, where you can send a test or remove it. A device whose subscription the push service no longer knows (the app was removed or notifications were turned off) is removed automatically.

The notification for an alert is replaced by its *Resolved* notification. The keys Talos Controller signs push messages with are created on first start and stored in `DATA_DIR/alerts-push.json`; if that file is lost, every device has to enable notifications again.

### ntfy

Enter the topic URL, e.g. `https://ntfy.sh/my-cluster-alerts` or the URL of your own ntfy server, and subscribe to the same topic in the ntfy app. Anyone who knows a topic on ntfy.sh can read and post to it, so pick a hard-to-guess name or use an access token (`tk_…`). Failures are sent with high priority, warnings with default priority and *Resolved* messages with low priority.

### Email

Enter the SMTP server, encryption, username/password if the server needs them, the sender and one or more recipients.

| Encryption | Default port |
|---|---|
| STARTTLS (default) | 587 |
| TLS | 465 |
| None | 25 – login is refused without encryption unless the server is `localhost` |

### Links

Set **App URL** (e.g. `http://talos-controller.lan:8080`) to get a link to the Alerts page in ntfy and email notifications. Push notifications always open the Alerts page.

## Limits

Alerts run inside Talos Controller. If the machine or container running it goes down, nothing is alerted. Run it outside the cluster (e.g. Docker Compose on a separate machine) so it keeps watching when the cluster has problems.

Secrets (ntfy token, SMTP password) are stored in `DATA_DIR/alerts-config.json` (mode 600) and never sent back to the browser.
