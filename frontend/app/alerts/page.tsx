"use client";

import Link from "next/link";
import { useState } from "react";
import { api, type Alert, type AlertStatus } from "@/lib/api";
import { usePoll } from "@/lib/hooks";
import { ago, dateTime } from "@/lib/format";
import { ErrorBox, Loading, PageHead, RefreshButton, StatusDot } from "@/components/ui";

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
              No notification channel is configured. Alerts are only shown on this page until you add push, ntfy or
              email in <Link href="/settings/">Settings</Link>.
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
