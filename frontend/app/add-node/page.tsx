"use client";

import { useState } from "react";
import { api, type MaintenanceInfo } from "@/lib/api";
import { bytes } from "@/lib/format";
import { ErrorBox, PageHead, Spinner } from "@/components/ui";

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

      {info ? <ScanResult info={info} /> : null}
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
