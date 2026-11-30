"use client";

import { useEffect, useRef, useState } from "react";
import { api } from "@/lib/api";
import { usePoll } from "@/lib/hooks";
import { Confirm, ErrorBox, Loading, Spinner } from "@/components/ui";

/** True when the backend has K8S_WRITE enabled. */
export function useKubeWrite(): boolean {
  const caps = usePoll(() => api.get<{ write: boolean }>("/k8s/capabilities"), 0);
  return caps.data?.write ?? false;
}

const enc = encodeURIComponent;

interface Target {
  kind: string;
  namespace: string;
  name: string;
}

function ModalShell({ target, title, wide, onClose, children }: { target: Target; title?: string; wide?: boolean; onClose: () => void; children: React.ReactNode }) {
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" style={{ maxWidth: wide ? 1000 : 520, maxHeight: "92vh", overflow: "auto" }} onClick={(e) => e.stopPropagation()} role="dialog" aria-modal="true">
        <div className="card-head">
          <h2>
            {title ? <span className="faint">{title} </span> : null}
            <span className="faint">{target.namespace}/</span>
            {target.name}
          </h2>
          <button className="btn btn-sm" onClick={onClose}>
            Close
          </button>
        </div>
        <div className="card-body stack">{children}</div>
      </div>
    </div>
  );
}

/** Delete / Edit / Scale / Restart / Shell buttons for a table row. */
export function RowActions({
  kind,
  namespace,
  name,
  editable = false,
  scalable = false,
  shell,
  onChanged,
}: Target & { editable?: boolean; scalable?: boolean; shell?: { containers: string[] }; onChanged: () => void }) {
  const [mode, setMode] = useState<"delete" | "edit" | "scale" | "restart" | "shell" | null>(null);
  const t = { kind, namespace, name };
  const close = () => setMode(null);

  return (
    <>
      <span className="row" style={{ justifyContent: "flex-end", gap: 6 }}>
        {shell ? (
          <button className="btn btn-sm" onClick={() => setMode("shell")}>
            Shell
          </button>
        ) : null}
        {editable ? (
          <button className="btn btn-sm" onClick={() => setMode("edit")}>
            Edit
          </button>
        ) : null}
        {scalable ? (
          <>
            <button className="btn btn-sm" onClick={() => setMode("scale")}>
              Scale
            </button>
            <button className="btn btn-sm" onClick={() => setMode("restart")}>
              Restart
            </button>
          </>
        ) : null}
        <button className="btn btn-sm btn-danger" onClick={() => setMode("delete")}>
          Delete
        </button>
      </span>

      <Confirm
        open={mode === "delete"}
        title={`Delete ${singular(kind)}`}
        danger
        confirmLabel="Delete"
        typeToConfirm={kind === "pods" ? undefined : name}
        onConfirm={async () => {
          await api.del(`/k8s/resource/${kind}/${enc(namespace)}/${enc(name)}`);
          onChanged();
        }}
        onClose={close}
      >
        <p>
          Permanently delete <strong>{namespace}/{name}</strong>?
          {kind === "pods" ? " If it is managed by a controller, a replacement pod will be created." : null}
          {kind === "deployments" ? " All of its pods will be removed." : null}
          {kind === "secrets" ? " Workloads that use this secret may stop working." : null}
        </p>
      </Confirm>

      <Confirm
        open={mode === "restart"}
        title="Restart deployment"
        confirmLabel="Restart"
        onConfirm={async () => {
          await api.post(`/k8s/deployments/${enc(namespace)}/${enc(name)}/restart`);
          onChanged();
        }}
        onClose={close}
      >
        <p>
          Roll all pods of <strong>{namespace}/{name}</strong> (like <code>kubectl rollout restart</code>)?
        </p>
      </Confirm>

      {mode === "scale" ? <ScaleModal target={t} onClose={close} onChanged={onChanged} /> : null}
      {mode === "edit" ? <YamlModal target={t} onClose={close} onChanged={onChanged} /> : null}
      {mode === "shell" && shell ? <TerminalModal target={t} containers={shell.containers} onClose={close} /> : null}
    </>
  );
}

function singular(kind: string): string {
  const m: Record<string, string> = { pods: "pod", deployments: "deployment", services: "service", httproutes: "HTTPRoute", configmaps: "ConfigMap", secrets: "secret" };
  return m[kind] ?? kind;
}

function ScaleModal({ target, onClose, onChanged }: { target: Target; onClose: () => void; onChanged: () => void }) {
  const [replicas, setReplicas] = useState("");
  const current = usePoll(() => api.get<{ yaml: string }>(`/k8s/yaml/deployments/${enc(target.namespace)}/${enc(target.name)}`), 0);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    const m = current.data?.yaml.match(/^\s{2}replicas:\s*(\d+)/m);
    if (m && replicas === "") setReplicas(m[1]);
  }, [current.data, replicas]);

  const n = Number(replicas);
  const valid = replicas !== "" && Number.isInteger(n) && n >= 0 && n <= 1000;

  return (
    <ModalShell target={target} title="Scale" onClose={onClose}>
      <ErrorBox error={current.error} />
      <label className="field">
        <span>Replicas</span>
        <input type="text" inputMode="numeric" value={replicas} autoFocus onChange={(e) => setReplicas(e.target.value)} />
      </label>
      {n === 0 && valid ? <div className="warn-box">Scaling to 0 stops all pods of this deployment.</div> : null}
      <ErrorBox error={err} />
      <div className="row" style={{ justifyContent: "flex-end" }}>
        <button className="btn" disabled={busy} onClick={onClose}>
          Cancel
        </button>
        <button
          className="btn btn-primary"
          disabled={busy || !valid}
          onClick={async () => {
            setBusy(true);
            setErr(null);
            try {
              await api.post(`/k8s/deployments/${enc(target.namespace)}/${enc(target.name)}/scale`, { replicas: n });
              onChanged();
              onClose();
            } catch (e) {
              setErr(e instanceof Error ? e.message : String(e));
            } finally {
              setBusy(false);
            }
          }}
        >
          {busy ? <Spinner /> : null} Scale
        </button>
      </div>
    </ModalShell>
  );
}

function YamlModal({ target, onClose, onChanged }: { target: Target; onClose: () => void; onChanged: () => void }) {
  const path = `/k8s/yaml/${target.kind}/${enc(target.namespace)}/${enc(target.name)}`;
  const loaded = usePoll(() => api.get<{ yaml: string }>(path), 0);
  const [text, setText] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [confirmClose, setConfirmClose] = useState(false);

  const value = text ?? loaded.data?.yaml ?? "";
  const dirty = text !== null && text !== loaded.data?.yaml;

  return (
    <>
      <ModalShell target={target} title="Edit" wide onClose={() => (dirty ? setConfirmClose(true) : onClose())}>
        <ErrorBox error={loaded.error} />
        {loaded.loading && !loaded.data ? <Loading /> : null}
        {loaded.data ? (
          <>
            <textarea
              value={value}
              onChange={(e) => setText(e.target.value)}
              spellCheck={false}
              rows={26}
              style={{ whiteSpace: "pre", overflow: "auto", tabSize: 2 }}
              onKeyDown={(e) => {
                if (e.key === "Tab") {
                  e.preventDefault();
                  const el = e.currentTarget;
                  const { selectionStart: s, selectionEnd: en } = el;
                  setText(value.slice(0, s) + "  " + value.slice(en));
                  requestAnimationFrame(() => el.setSelectionRange(s + 2, s + 2));
                }
              }}
            />
            <ErrorBox error={err} />
            <div className="row" style={{ justifyContent: "flex-end" }}>
              <span className="muted small spacer">Saved as a full replace. Fails if the object changed since it was loaded.</span>
              <button className="btn" disabled={busy} onClick={() => (dirty ? setConfirmClose(true) : onClose())}>
                Cancel
              </button>
              <button
                className="btn btn-primary"
                disabled={busy || !dirty}
                onClick={async () => {
                  setBusy(true);
                  setErr(null);
                  try {
                    await api.put(path, { yaml: value });
                    onChanged();
                    onClose();
                  } catch (e) {
                    setErr(e instanceof Error ? e.message : String(e));
                  } finally {
                    setBusy(false);
                  }
                }}
              >
                {busy ? <Spinner /> : null} Save
              </button>
            </div>
          </>
        ) : null}
      </ModalShell>
      <Confirm open={confirmClose} title="Discard changes?" danger confirmLabel="Discard" onConfirm={onClose} onClose={() => setConfirmClose(false)}>
        <p>Your edits to {target.name} have not been saved.</p>
      </Confirm>
    </>
  );
}

function TerminalModal({ target, containers, onClose }: { target: Target; containers: string[]; onClose: () => void }) {
  const [container, setContainer] = useState(containers[0] ?? "");
  const [state, setState] = useState<"connecting" | "open" | "closed">("connecting");
  const [session, setSession] = useState(0);
  const host = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let disposed = false;
    let cleanup = () => {};
    setState("connecting");

    void (async () => {
      const [{ Terminal }, { FitAddon }] = await Promise.all([import("@xterm/xterm"), import("@xterm/addon-fit")]);
      if (disposed || !host.current) return;

      const css = getComputedStyle(document.documentElement);
      const term = new Terminal({
        cursorBlink: true,
        fontFamily: css.getPropertyValue("--mono").trim() || "monospace",
        fontSize: 13,
        theme: { background: "#0d1117", foreground: "#e6edf3" },
      });
      const fit = new FitAddon();
      term.loadAddon(fit);
      term.open(host.current);
      fit.fit();
      term.focus();

      const proto = location.protocol === "https:" ? "wss" : "ws";
      const ws = new WebSocket(
        `${proto}://${location.host}/api/k8s/pods/${enc(target.namespace)}/${enc(target.name)}/exec?container=${enc(container)}`,
      );
      ws.binaryType = "arraybuffer";
      const textEnc = new TextEncoder();
      const sendSize = () => {
        if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ cols: term.cols, rows: term.rows }));
      };

      ws.onopen = () => {
        setState("open");
        sendSize();
      };
      ws.onmessage = (ev) => term.write(new Uint8Array(ev.data as ArrayBuffer));
      ws.onclose = () => {
        setState("closed");
        term.write("\r\n\x1b[90m[session closed]\x1b[0m\r\n");
      };
      ws.onerror = () => term.write("\r\n\x1b[31m[connection error]\x1b[0m\r\n");

      const data = term.onData((d) => {
        if (ws.readyState === WebSocket.OPEN) ws.send(textEnc.encode(d));
      });
      const resize = term.onResize(sendSize);
      const ro = new ResizeObserver(() => fit.fit());
      ro.observe(host.current);

      cleanup = () => {
        ro.disconnect();
        data.dispose();
        resize.dispose();
        ws.close();
        term.dispose();
      };
    })();

    return () => {
      disposed = true;
      cleanup();
    };
  }, [target.namespace, target.name, container, session]);

  return (
    <ModalShell target={target} title="Shell" wide onClose={onClose}>
      <div className="row wrap">
        <select value={container} onChange={(e) => setContainer(e.target.value)} style={{ width: 200 }} aria-label="Container" disabled={containers.length < 2}>
          {containers.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>
        <span className={`badge ${state === "open" ? "ok" : state === "closed" ? "fail" : "warn"}`}>{state}</span>
        <span className="spacer" />
        <button className="btn btn-sm" onClick={() => setSession((n) => n + 1)}>
          Reconnect
        </button>
      </div>
      <div ref={host} style={{ background: "#0d1117", borderRadius: 8, padding: 8, height: 460 }} />
    </ModalShell>
  );
}
