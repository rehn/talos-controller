"use client";

import { useRouter } from "next/navigation";
import { useState } from "react";
import { api, type Job, type RemovalCheck } from "@/lib/api";
import { usePoll } from "@/lib/hooks";
import { Confirm, ErrorBox, Loading } from "@/components/ui";

// Mount only while open: the check queries etcd and every node.
export function RemoveNodeDialog({ name, onClose }: { name: string; onClose: () => void }) {
  const router = useRouter();
  const [reboot, setReboot] = useState(true);
  const check = usePoll(() => api.get<RemovalCheck>(`/nodes/${encodeURIComponent(name)}/removal`), 0, [name]);
  const c = check.data;

  return (
    <Confirm
      open
      title={`Remove ${name} from the cluster?`}
      danger
      confirmLabel="Remove node"
      disabled={!c || c.blockers.length > 0}
      typeToConfirm={name}
      onClose={onClose}
      onConfirm={async (typed) => {
        const job = await api.post<Job>(`/nodes/${encodeURIComponent(name)}/remove`, { confirm: typed, reboot });
        router.push(`/jobs/?id=${job.id}`);
      }}
    >
      {c?.forget ? (
        <p>
          The node is not answering, so the machine is left as it is: the app
          {c.node.role === "controlplane" ? " removes its etcd member and" : ""} deletes the Kubernetes node, and its
          pods are rescheduled on other nodes.
        </p>
      ) : (
        <p>
          Talos cordons and drains the node
          {c?.node.role === "controlplane" ? ", removes it from etcd" : ""}, then{" "}
          <strong>wipes every disk in the machine</strong>, including data disks. Afterwards the Kubernetes node is
          deleted. This cannot be undone.
        </p>
      )}

      <ErrorBox error={check.error} />
      {!c && !check.error ? <Loading label="Checking whether the node can be removed…" /> : null}

      {c && c.blockers.length > 0 ? (
        <div className="err-box" style={{ marginBottom: 12 }}>
          <strong>Can&apos;t remove this node:</strong>
          <ul style={{ margin: "4px 0 0", paddingLeft: 20 }}>
            {c.blockers.map((b) => (
              <li key={b}>{b}</li>
            ))}
          </ul>
        </div>
      ) : null}

      {c && c.warnings.length > 0 ? (
        <div className="warn-box" style={{ marginBottom: 12 }}>
          <ul style={{ margin: 0, paddingLeft: 20 }}>
            {c.warnings.map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        </div>
      ) : null}

      {c && c.blockers.length === 0 && !c.forget ? (
        <div className="field">
          <span>After the wipe</span>
          <label className="check">
            <input type="radio" name="after" checked={reboot} onChange={() => setReboot(true)} />
            Reboot – boots into maintenance mode if it has other boot media (ISO, USB, PXE)
          </label>
          <label className="check">
            <input type="radio" name="after" checked={!reboot} onChange={() => setReboot(false)} />
            Power off – for a machine that is being decommissioned
          </label>
        </div>
      ) : null}
    </Confirm>
  );
}
