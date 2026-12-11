"use client";

import { useEffect, useState } from "react";
import { api, type Alert, type AlertConfig, type AlertStatus } from "@/lib/api";
import { usePoll } from "@/lib/hooks";
import { ago, dateTime } from "@/lib/format";
import { ErrorBox, Loading, PageHead, RefreshButton, Spinner, StatusDot } from "@/components/ui";

const SILENCE_CHOICES = [
  { label: "1 h", minutes: 60 },
  { label: "24 h", minutes: 24 * 60 },
];

export default function AlertsPage() {
  const status = usePoll(() => api.get<AlertStatus>("/alerts"), 15000);
  const [err, setErr] = useState<string | null>(null);
  const s = status.data;

  async function act(fn: () => Promise<unknown>) {
    setErr(null);
    try {
      await fn();
      await status.refresh();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  }

  return (
    <>
      <PageHead
        title="Alerts"
        subtitle={s ? `Checked every minute${s.lastRun ? `, last ${ago(s.lastRun)}` : ""}` : undefined}
      >
        <RefreshButton onClick={status.refresh} lastUpdated={status.lastUpdated} />
      </PageHead>

      <ErrorBox error={status.error ?? err} />
      {status.loading && !s ? <Loading /> : null}

      {s ? (
        <>
          {s.lastError ? <div className="err-box">Last check failed: {s.lastError}</div> : null}
          {s.notifyError ? (
            <div className="warn-box" style={{ marginTop: 12 }}>
              Sending notifications failed{s.undelivered > 0 ? ` (${s.undelivered} waiting, retried every minute)` : ""}:{" "}
              {s.notifyError}
            </div>
          ) : null}
          {s.channels.length === 0 ? (
            <div className="warn-box" style={{ marginTop: 12 }}>
              No notification channel is configured. Alerts are only shown on this page until you add ntfy or email
              below.
            </div>
          ) : null}

          <ActiveAlerts status={s} onSilence={(key, minutes) => act(() => api.post("/alerts/silences", { key, minutes }))} />

          {s.silences.length > 0 || s.jobSilenced.length > 0 ? (
            <div className="card">
              <div className="card-head">
                <h2>Silences</h2>
              </div>
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>Silenced</th>
                      <th>Until</th>
                      <th>Reason</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {s.jobSilenced.map((n) => (
                      <tr key={"job-" + n}>
                        <td>{n === "*" ? "all alerts" : `node ${n}`}</td>
                        <td>job finishes</td>
                        <td className="muted">a running job takes {n === "*" ? "nodes" : "it"} down on purpose</td>
                        <td />
                      </tr>
                    ))}
                    {s.silences.map((x) => (
                      <tr key={x.id}>
                        <td>{x.node ? `node ${x.node}` : <span className="mono">{x.key}</span>}</td>
                        <td>{x.until ? dateTime(x.until) : "node is healthy again"}</td>
                        <td className="muted">{x.reason ?? ""}</td>
                        <td style={{ textAlign: "right" }}>
                          <button className="btn" onClick={() => act(() => api.del(`/alerts/silences/${x.id}`))}>
                            Remove
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          ) : null}

          <NotificationSettings onSaved={status.refresh} />

          <div className="card">
            <div className="card-head">
              <h2>History</h2>
            </div>
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Alert</th>
                    <th>Started</th>
                    <th>Resolved</th>
                  </tr>
                </thead>
                <tbody>
                  {s.history.length === 0 ? (
                    <tr>
                      <td colSpan={3} className="muted">
                        No resolved alerts yet.
                      </td>
                    </tr>
                  ) : (
                    s.history.map((a) => (
                      <tr key={a.key + a.resolvedAt}>
                        <td>
                          <span className="row">
                            <StatusDot status={a.severity} />
                            {a.title}
                          </span>
                        </td>
                        <td>{dateTime(a.since)}</td>
                        <td>{dateTime(a.resolvedAt)}</td>
                      </tr>
                    ))
                  )}
                </tbody>
              </table>
            </div>
          </div>
        </>
      ) : null}
    </>
  );
}

function stateOf(a: Alert, delayMinutes: number): string {
  if (a.silenced) return "silenced";
  if (a.firedAt) return `notified ${ago(a.firedAt)}`;
  const left = delayMinutes * 60 - (Date.now() - new Date(a.since).getTime()) / 1000;
  return left > 0 ? `notifies in ${Math.ceil(left / 60)} min if it persists` : "notifying…";
}

function ActiveAlerts({ status, onSilence }: { status: AlertStatus; onSilence: (key: string, minutes: number) => void }) {
  return (
    <div className="card">
      <div className="card-head">
        <h2>Active</h2>
      </div>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Alert</th>
              <th>Since</th>
              <th>State</th>
              <th style={{ textAlign: "right" }}>Silence</th>
            </tr>
          </thead>
          <tbody>
            {status.active.length === 0 ? (
              <tr>
                <td colSpan={4} className="muted">
                  Nothing is wrong right now.
                </td>
              </tr>
            ) : (
              status.active.map((a) => (
                <tr key={a.key}>
                  <td>
                    <span className="row">
                      <StatusDot status={a.severity} />
                      <span>
                        {a.title}
                        {a.detail ? <div className="muted small">{a.detail}</div> : null}
                      </span>
                    </span>
                  </td>
                  <td title={dateTime(a.since)}>{ago(a.since)}</td>
                  <td className="muted">{stateOf(a, status.delayMinutes)}</td>
                  <td style={{ textAlign: "right", whiteSpace: "nowrap" }}>
                    {SILENCE_CHOICES.map((c) => (
                      <button key={c.minutes} className="btn" style={{ marginLeft: 6 }} onClick={() => onSilence(a.key, c.minutes)}>
                        {c.label}
                      </button>
                    ))}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}

function NotificationSettings({ onSaved }: { onSaved: () => void }) {
  const cfg = usePoll(() => api.get<AlertConfig>("/alerts/config"), 0);
  const [form, setForm] = useState<AlertConfig | null>(null);
  const [to, setTo] = useState("");
  const [ntfyToken, setNtfyToken] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    if (cfg.data && !form) {
      setForm(cfg.data);
      setTo(cfg.data.email.to.join(", "));
    }
  }, [cfg.data, form]);

  if (cfg.error) return <ErrorBox error={cfg.error} />;
  if (!form) return null;

  const set = (f: (c: AlertConfig) => void) => {
    const next = structuredClone(form);
    f(next);
    setForm(next);
  };

  async function save(): Promise<boolean> {
    if (!form) return false;
    const saved = await api.put<AlertConfig>("/alerts/config", {
      delayMinutes: form.delayMinutes,
      appUrl: form.appUrl,
      ntfy: { url: form.ntfy.url, token: ntfyToken },
      email: {
        host: form.email.host,
        port: form.email.port || 0,
        username: form.email.username,
        password,
        from: form.email.from,
        to: to.split(/[,\s]+/).filter(Boolean),
        tls: form.email.tls,
      },
    });
    setForm(saved);
    setTo(saved.email.to.join(", "));
    setNtfyToken("");
    setPassword("");
    onSaved();
    return true;
  }

  async function run(kind: "save" | "test") {
    setBusy(kind);
    setMsg(null);
    try {
      await save();
      if (kind === "save") {
        setMsg({ ok: true, text: "Saved." });
      } else {
        const res = await api.post<Record<string, string>>("/alerts/test");
        const failed = Object.entries(res).filter(([, e]) => e);
        setMsg(
          failed.length === 0
            ? { ok: true, text: `Test sent via ${Object.keys(res).join(" and ")}.` }
            : { ok: false, text: failed.map(([ch, e]) => `${ch}: ${e}`).join("; ") },
        );
      }
    } catch (e) {
      setMsg({ ok: false, text: e instanceof Error ? e.message : String(e) });
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="card">
      <div className="card-head">
        <h2>Notifications</h2>
      </div>
      <div className="card-body stack">
        <div className="grid grid-2">
          <label className="field">
            Notify after a problem has lasted (minutes)
            <input
              type="number"
              min={1}
              max={60}
              value={form.delayMinutes}
              onChange={(e) => set((c) => (c.delayMinutes = Number(e.target.value)))}
            />
          </label>
          <label className="field">
            App URL for links in notifications (optional)
            <input
              type="text"
              placeholder="http://talos-controller.lan:8080"
              value={form.appUrl}
              onChange={(e) => set((c) => (c.appUrl = e.target.value))}
            />
          </label>
        </div>

        <h3 style={{ margin: "8px 0 0" }}>ntfy</h3>
        <div className="grid grid-2">
          <label className="field">
            Topic URL
            <input
              type="text"
              placeholder="https://ntfy.sh/my-cluster-alerts"
              value={form.ntfy.url}
              onChange={(e) => set((c) => (c.ntfy.url = e.target.value))}
            />
          </label>
          <label className="field">
            Access token (optional)
            <input
              type="password"
              placeholder={form.ntfy.tokenSet ? "stored – leave empty to keep" : "tk_…"}
              value={ntfyToken}
              onChange={(e) => setNtfyToken(e.target.value)}
            />
          </label>
        </div>
        <p className="muted small" style={{ margin: 0 }}>
          Anyone who knows a topic on ntfy.sh can read it, so pick a hard-to-guess name or use a token.
        </p>

        <h3 style={{ margin: "8px 0 0" }}>Email</h3>
        <div className="grid grid-2">
          <label className="field">
            SMTP server
            <input
              type="text"
              placeholder="smtp.example.com"
              value={form.email.host}
              onChange={(e) => set((c) => (c.email.host = e.target.value))}
            />
          </label>
          <div className="grid grid-2">
            <label className="field">
              Encryption
              <select
                value={form.email.tls || "starttls"}
                onChange={(e) => set((c) => (c.email.tls = e.target.value as AlertConfig["email"]["tls"]))}
              >
                <option value="starttls">STARTTLS</option>
                <option value="tls">TLS</option>
                <option value="none">None</option>
              </select>
            </label>
            <label className="field">
              Port
              <input
                type="number"
                placeholder="default"
                value={form.email.port || ""}
                onChange={(e) => set((c) => (c.email.port = Number(e.target.value)))}
              />
            </label>
          </div>
          <label className="field">
            Username (optional)
            <input type="text" value={form.email.username} onChange={(e) => set((c) => (c.email.username = e.target.value))} />
          </label>
          <label className="field">
            Password
            <input
              type="password"
              placeholder={form.email.passwordSet ? "stored – leave empty to keep" : ""}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </label>
          <label className="field">
            From
            <input
              type="text"
              placeholder="Talos Controller <alerts@example.com>"
              value={form.email.from}
              onChange={(e) => set((c) => (c.email.from = e.target.value))}
            />
          </label>
          <label className="field">
            To (comma-separated)
            <input type="text" value={to} onChange={(e) => setTo(e.target.value)} />
          </label>
        </div>

        {msg ? <div className={msg.ok ? "muted" : "err-box"}>{msg.text}</div> : null}

        <div className="row" style={{ justifyContent: "flex-end" }}>
          <button className="btn" disabled={busy !== null} onClick={() => run("test")}>
            {busy === "test" ? <Spinner /> : null}
            Save and send test
          </button>
          <button className="btn btn-primary" disabled={busy !== null} onClick={() => run("save")}>
            {busy === "save" ? <Spinner /> : null}
            Save
          </button>
        </div>
      </div>
    </div>
  );
}
