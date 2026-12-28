import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, get, type Admin, type AppState, type General } from "../api";
import { Card, Check, Field, Form, Loading, Modal, Page, SenderEditor, useConfirmedDelete, useToast, when } from "../ui";
import { NtfyConnectionForm } from "./Setup";
import { useMeta } from "./Topics";

export function Settings() {
  const toast = useToast();
  return (
    <Page title="Settings">
      <Card title="ntfy connection">
        <NtfyConnectionForm onSaved={() => toast("ntfy connection saved")} />
      </Card>
      <GeneralSettings />
      <Admins />
      <ChangePassword />
    </Page>
  );
}

function GeneralSettings() {
  const toast = useToast();
  const meta = useMeta();
  const q = useQuery({ queryKey: ["settings", "general"], queryFn: () => get<General>("/settings/general") });
  const [g, setG] = useState<General | null>(null);
  useEffect(() => {
    if (q.data && !g) setG(q.data);
  }, [q.data, g]);
  if (!g) return <Loading error={q.error} />;
  const set = (patch: Partial<General>) => setG({ ...g, ...patch });
  return (
    <Card title="General">
      <Form
        submit="Save settings"
        onSubmit={async () => {
          setG(await api<General>("PUT", "/settings/general", g));
          toast("Settings saved");
        }}
      >
        <Field label="Public publish URL" hint="The address publishers use to reach the publish port, e.g. https://push.example.com. Only used to show examples.">
          <input type="url" value={g.publish_url} placeholder="https://push.example.com" onChange={(e) => set({ publish_url: e.target.value })} />
        </Field>
        <div className="inline-fields">
          <Field label="Reconcile every (minutes)" hint="0 turns scheduled runs off.">
            <input type="number" min={0} value={g.reconcile_interval_minutes} onChange={(e) => set({ reconcile_interval_minutes: Number(e.target.value) })} />
          </Field>
          <Field label="When reconcile finds a difference">
            <select value={g.reconcile_mode} onChange={(e) => set({ reconcile_mode: e.target.value as General["reconcile_mode"] })}>
              <option value="repair">Repair what the manager owns</option>
              <option value="report">Report only, change nothing</option>
            </select>
          </Field>
          <Field label="Keep audit entries (days)" hint="0 keeps them forever.">
            <input type="number" min={0} value={g.audit_retention_days} onChange={(e) => set({ audit_retention_days: Number(e.target.value) })} />
          </Field>
        </div>
        <div className="field">
          <Check checked={g.audit_store_content} onChange={(v) => set({ audit_store_content: v })}>
            Record message titles and text in the audit log
            <div className="hint">Off by default: the log then holds only metadata such as publisher, topic, time and result.</div>
          </Check>
        </div>
        <h2 style={{ margin: "18px 0 10px" }}>Default sender visibility</h2>
        <p className="muted small">Used when neither the topic, the publisher nor their combination sets its own.</p>
        <SenderEditor value={g.sender} onChange={(v) => set({ sender: v ?? { mode: "hidden" } })} meta={meta.data} />
      </Form>
    </Card>
  );
}

function Admins() {
  const state = useQuery({ queryKey: ["state"], queryFn: () => get<AppState>("/state") });
  const q = useQuery({ queryKey: ["admins"], queryFn: () => get<Admin[]>("/admins") });
  const [adding, setAdding] = useState(false);
  const confirmDelete = useConfirmedDelete();
  return (
    <Card
      title="Administrators"
      actions={
        <button className="btn small" onClick={() => setAdding(true)}>
          Add admin
        </button>
      }
      flush
    >
      {!q.data ? (
        <Loading error={q.error} />
      ) : (
        <table>
          <thead>
            <tr>
              <th>Username</th>
              <th>Created</th>
              <th>Last sign-in</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {q.data.map((a) => (
              <tr key={a.id}>
                <td>{a.username}</td>
                <td>{when(a.created_at)}</td>
                <td>{when(a.last_login_at)}</td>
                <td className="actions">
                  {a.id === state.data?.admin?.id ? (
                    <span className="muted small">you</span>
                  ) : (
                    <button className="btn small danger" onClick={() => confirmDelete(`Delete the admin ${a.username}? They are signed out everywhere.`, `/admins/${a.id}`)}>
                      Delete
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {adding && <AddAdmin onClose={() => setAdding(false)} />}
    </Card>
  );
}

function AddAdmin({ onClose }: { onClose: () => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  return (
    <Modal title="Add administrator" onClose={onClose}>
      <Form
        submit="Add admin"
        onCancel={onClose}
        onSubmit={async () => {
          await api("POST", "/admins", { username, password });
          onClose();
        }}
      >
        <Field label="Username">
          <input type="text" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" autoFocus required />
        </Field>
        <Field label="Password" hint="At least 10 characters. Every admin has full access.">
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" minLength={10} required />
        </Field>
      </Form>
    </Modal>
  );
}

function ChangePassword() {
  const toast = useToast();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [repeat, setRepeat] = useState("");
  return (
    <Card title="Change my password">
      <Form
        submit="Change password"
        onSubmit={async () => {
          if (next !== repeat) throw new Error("The two new passwords do not match.");
          await api("POST", "/account/password", { current_password: current, new_password: next });
          setCurrent("");
          setNext("");
          setRepeat("");
          toast("Password changed. Your other sessions were signed out.");
        }}
      >
        <div className="inline-fields">
          <Field label="Current password">
            <input type="password" value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" required />
          </Field>
          <Field label="New password">
            <input type="password" value={next} onChange={(e) => setNext(e.target.value)} autoComplete="new-password" minLength={10} required />
          </Field>
          <Field label="Repeat new password">
            <input type="password" value={repeat} onChange={(e) => setRepeat(e.target.value)} autoComplete="new-password" required />
          </Field>
        </div>
      </Form>
    </Card>
  );
}
