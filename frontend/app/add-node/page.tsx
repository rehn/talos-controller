"use client";

import { useRouter } from "next/navigation";
import { useEffect, useState } from "react";
import { api, type Job, type JoinPlan, type MaintenanceInfo, type Node } from "@/lib/api";
import { bytes } from "@/lib/format";
import { formatValue, prettyPath } from "@/lib/drift";
import { usePoll } from "@/lib/hooks";
import { Confirm, ErrorBox, PageHead, Spinner } from "@/components/ui";

export default function AddNodePage() {
  const [ip, setIp] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [info, setInfo] = useState<MaintenanceInfo | null>(null);

  async function scan() {
    setBusy(true);
    setErr(null);
    setInfo(null);
    try {
      setInfo(await api.get<MaintenanceInfo>(`/maintenance?ip=${encodeURIComponent(ip.trim())}`));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <PageHead title="Add node" subtitle="Find a machine booted into Talos maintenance mode" />

      <div className="card">
        <div className="card-body stack">
          <p className="muted" style={{ margin: 0 }}>
            Boot the machine from a Talos ISO, USB stick, PXE or (Raspberry Pi) SD image without a config. It then
            waits in maintenance mode and shows its IP on the console. Maintenance mode has no authentication, so
            only do this on a network you trust.
          </p>
          <form
            className="row wrap"
            onSubmit={(e) => {
              e.preventDefault();
              void scan();
            }}
          >
            <label className="field" style={{ flex: "1 1 220px" }}>
              IP address
              <input type="text" value={ip} placeholder="192.168.1.50" onChange={(e) => setIp(e.target.value)} />
            </label>
            <button className="btn btn-primary" type="submit" disabled={busy || !ip.trim()} style={{ alignSelf: "flex-end" }}>
              {busy ? <Spinner /> : null}
              Scan
            </button>
          </form>
          <ErrorBox error={err} />
        </div>
      </div>

      {info ? (
        <>
          <ScanResult info={info} />
          <Configure key={info.ip} info={info} />
        </>
      ) : null}
    </>
  );
}

function ScanResult({ info }: { info: MaintenanceInfo }) {
  return (
    <>
      <div className="card">
        <div className="card-head">
          <h2>{info.ip}</h2>
        </div>
        <div className="card-body stack">
          <div className="row wrap">
            <span className="badge accent">maintenance mode</span>
            {info.talosVersion ? <span className="badge">Talos {info.talosVersion}</span> : null}
            {info.arch ? <span className="badge">{info.arch}</span> : null}
            {info.secureBoot !== undefined ? (
              <span className="badge">{info.secureBoot ? "Secure Boot" : "no Secure Boot"}</span>
            ) : null}
          </div>
          {info.errors.length > 0 ? (
            <div className="warn-box">
              Could not read: {info.errors.join("; ")}
            </div>
          ) : null}
        </div>
      </div>

      <div className="card">
        <div className="card-head">
          <h2>Network interfaces</h2>
        </div>
        <div className="card-body">
          <p className="muted small" style={{ marginTop: 0 }}>
            To give the node a fixed IP, add a DHCP reservation for its MAC address now, before it is configured.
          </p>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Interface</th>
                <th>MAC address</th>
                <th>Link</th>
                <th>Driver</th>
              </tr>
            </thead>
            <tbody>
              {info.links.length === 0 ? (
                <tr>
                  <td colSpan={4} className="muted">
                    No physical interfaces reported.
                  </td>
                </tr>
              ) : (
                info.links.map((l) => (
                  <tr key={l.name}>
                    <td className="mono">{l.name}</td>
                    <td className="mono">{l.mac}</td>
                    <td>{l.up ? <span className="badge ok">up</span> : <span className="badge">down</span>}</td>
                    <td className="muted">{l.driver ?? ""}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </div>

      <div className="card">
        <div className="card-head">
          <h2>Disks</h2>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Device</th>
                <th>Size</th>
                <th>Model</th>
                <th>Serial</th>
                <th>Type</th>
              </tr>
            </thead>
            <tbody>
              {info.disks.length === 0 ? (
                <tr>
                  <td colSpan={5} className="muted">
                    No disks reported.
                  </td>
                </tr>
              ) : (
                info.disks.map((d) => (
                  <tr key={d.devPath}>
                    <td className="mono">{d.devPath}</td>
                    <td>{bytes(d.size)}</td>
                    <td>{d.model ?? ""}</td>
                    <td className="mono muted">{d.serial ?? ""}</td>
                    <td className="muted">
                      {[d.transport, d.rotational ? "HDD" : null, d.readonly ? "read-only" : null]
                        .filter(Boolean)
                        .join(" · ")}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </div>
    </>
  );
}

function Configure({ info }: { info: MaintenanceInfo }) {
  const nodes = usePoll(() => api.get<Node[]>("/nodes"), 0);
  const workers = (nodes.data ?? []).filter((n) => n.role === "worker" && n.reachable);
  const disks = info.disks.filter((d) => !d.readonly);
  const [template, setTemplate] = useState("");
  const [hostname, setHostname] = useState("");
  const [disk, setDisk] = useState(disks[0]?.devPath ?? "");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [plan, setPlan] = useState<JoinPlan | null>(null);

  // Default to a worker of the same architecture: its installer carries the
  // right board overlay and extensions.
  useEffect(() => {
    if (template || workers.length === 0) return;
    setTemplate((workers.find((n) => n.arch === info.arch) ?? workers[0]).name);
  }, [template, workers, info.arch]);

  async function preview() {
    setBusy(true);
    setErr(null);
    setPlan(null);
    try {
      setPlan(await api.post<JoinPlan>("/maintenance/plan", { ip: info.ip, template, hostname: hostname.trim(), disk }));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <div className="card">
        <div className="card-head">
          <h2>Configure as worker</h2>
        </div>
        <div className="card-body stack">
          <p className="muted" style={{ margin: 0 }}>
            The config is cloned from an existing worker: same cluster secrets, settings and installer image, with
            this machine&apos;s hostname and install disk. Its network gets DHCP.
          </p>
          <div className="grid grid-2">
            <label className="field">
              Template worker
              <select value={template} onChange={(e) => setTemplate(e.target.value)}>
                {workers.map((n) => (
                  <option key={n.name} value={n.name}>
                    {n.name} ({n.arch}, Talos {n.talosVersion})
                  </option>
                ))}
              </select>
            </label>
            <label className="field">
              Hostname
              <input type="text" value={hostname} placeholder="worker-04" onChange={(e) => setHostname(e.target.value)} />
            </label>
            <label className="field">
              Install disk (wiped)
              <select value={disk} onChange={(e) => setDisk(e.target.value)}>
                {disks.map((d) => (
                  <option key={d.devPath} value={d.devPath}>
                    {d.devPath} – {bytes(d.size)}
                    {d.model ? ` ${d.model}` : ""}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {nodes.error ? <ErrorBox error={nodes.error} /> : null}
          {nodes.data && workers.length === 0 ? (
            <div className="warn-box">There is no reachable worker to use as template.</div>
          ) : null}
          <ErrorBox error={err} />
          <div className="row" style={{ justifyContent: "flex-end" }}>
            <button
              className="btn btn-primary"
              disabled={busy || !template || !hostname.trim() || !disk}
              onClick={() => void preview()}
            >
              {busy ? <Spinner /> : null}
              Preview config
            </button>
          </div>
        </div>
      </div>

      {plan ? <PlanView plan={plan} /> : null}
    </>
  );
}

function PlanView({ plan }: { plan: JoinPlan }) {
  const router = useRouter();
  const [confirming, setConfirming] = useState(false);

  return (
    <div className="card">
      <div className="card-head">
        <h2>
          Config for {plan.hostname} (dry run)
        </h2>
      </div>
      <div className="card-body stack">
        <p className="muted" style={{ margin: 0 }}>
          Nothing has been sent to the machine yet. Secrets are redacted here and only leave Talos Controller when the
          config is sent to the machine.
        </p>
        <div>
          <div className="small muted">Installer image</div>
          <div className="mono">{plan.installImage}</div>
          <div className="small muted">{plan.imageReason}</div>
        </div>
        {plan.warnings.length > 0 ? (
          <div className="warn-box">
            {plan.warnings.map((w) => (
              <div key={w}>{w}</div>
            ))}
          </div>
        ) : null}
        {plan.removed.length > 0 ? (
          <p style={{ margin: 0 }}>
            Left out from {plan.template} (its own network settings):{" "}
            <span className="mono">{plan.removed.join(", ")}</span>
          </p>
        ) : null}
      </div>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Setting</th>
              <th>{plan.template}</th>
              <th>{plan.hostname}</th>
            </tr>
          </thead>
          <tbody>
            {plan.changes.map((c) => (
              <tr key={c.path}>
                <td className="mono">{prettyPath(c.path)}</td>
                <td className="mono muted">{c.before !== undefined ? formatValue(c.before) : "not set"}</td>
                <td className="mono">{c.after !== undefined ? formatValue(c.after) : "not set"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="card-body">
        <details>
          <summary>Full config</summary>
          <pre className="log">{plan.config}</pre>
        </details>
        <div className="row" style={{ justifyContent: "flex-end", marginTop: 12 }}>
          <button className="btn btn-primary" onClick={() => setConfirming(true)}>
            Add {plan.hostname} to the cluster
          </button>
        </div>
      </div>

      {confirming ? (
        <Confirm
          open
          title={`Add ${plan.hostname} to the cluster?`}
          danger
          confirmLabel="Add node"
          typeToConfirm={plan.hostname}
          onClose={() => setConfirming(false)}
          onConfirm={async (typed) => {
            const job = await api.post<Job>("/maintenance/apply", {
              ip: plan.ip,
              template: plan.template,
              hostname: plan.hostname,
              disk: plan.disk,
              confirm: typed,
            });
            router.push(`/jobs/?id=${job.id}`);
          }}
        >
          <p>
            The config is sent to {plan.ip}, which then <strong>wipes {plan.disk}</strong>, installs Talos, reboots and
            joins the cluster as worker {plan.hostname}. A job follows it until the node is Ready.
          </p>
          <p className="muted">
            Maintenance mode can&apos;t prove which machine answers on {plan.ip}, and the config contains the cluster
            secrets. Only continue on a network you trust.
          </p>
        </Confirm>
      ) : null}
    </div>
  );
}
