import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, get, type General, type ReconcileRun, type UnmanagedUser, type User } from "../api";
import { Badge, Card, Field, Form, Loading, Modal, Page, useAction, useToast, when } from "../ui";

export function Reconcile() {
  const navigate = useNavigate();
  const toast = useToast();
  const runs = useQuery({ queryKey: ["reconcile"], queryFn: () => get<ReconcileRun[]>("/reconcile") });
  const unmanaged = useQuery({ queryKey: ["reconcile", "unmanaged"], queryFn: () => get<UnmanagedUser[]>("/reconcile/unmanaged") });
  const general = useQuery({ queryKey: ["settings", "general"], queryFn: () => get<General>("/settings/general") });
  const [adopting, setAdopting] = useState<UnmanagedUser | null>(null);
  const [selected, setSelected] = useState<number | null>(null);
  const run = useAction(() => api<ReconcileRun>("POST", "/reconcile/run"), {
    onSuccess: (r) => {
      setSelected(null);
      toast(r.ok ? `Reconcile finished: ${r.repaired} repaired, ${r.reported} reported` : "Reconcile failed: " + r.error, !r.ok);
    },
  });

  const shown = runs.data?.find((r) => r.id === selected) ?? runs.data?.[0];
  const g = general.data;

  return (
    <Page
      title="Reconcile"
      intro={
        <>
          Compares what the manager has recorded with what ntfy actually enforces.{" "}
          {g &&
            (g.reconcile_mode === "repair"
              ? "Differences in users and grants the manager owns are repaired; anything it does not recognise is only reported."
              : "Report-only mode is on: nothing is changed.")}{" "}
          {g && (g.reconcile_interval_minutes > 0 ? `Runs every ${g.reconcile_interval_minutes} minutes.` : "Scheduled runs are off.")}
        </>
      }
      actions={
        <button className="btn primary" onClick={() => run.mutate()} disabled={run.isPending}>
          {run.isPending ? "Running…" : "Run now"}
        </button>
      }
    >
      {!runs.data ? (
        <Loading error={runs.error} />
      ) : !shown ? (
        <Card>
          <div className="empty">No run yet. The first one starts shortly after the ntfy connection is saved.</div>
        </Card>
      ) : (
        <Card
          title={
            <>
              Run of {when(shown.started_at)} <span className="muted">· {shown.trigger} · {shown.mode} mode</span>
            </>
          }
          actions={!shown.ok ? <Badge value="failed" kind="bad" /> : shown.findings.length === 0 ? <Badge value="in sync" kind="ok" /> : undefined}
          flush
        >
          {!shown.ok && <div className="card-body notice bad" style={{ margin: 16 }}>The run could not finish: {shown.error}</div>}
          {shown.ok && shown.findings.length === 0 && <div className="empty">PostgreSQL and ntfy agree. Nothing to report.</div>}
          {shown.findings.length > 0 && (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Severity</th>
                    <th>Subject</th>
                    <th>What was found</th>
                    <th>Outcome</th>
                  </tr>
                </thead>
                <tbody>
                  {shown.findings.map((f, i) => (
                    <tr key={i}>
                      <td>
                        <Badge value={f.severity} />
                      </td>
                      <td className="mono">{f.subject}</td>
                      <td>{f.detail}</td>
                      <td>{f.repaired ? <Badge value="repaired" kind="ok" /> : <Badge value="reported" />}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}

      <Card title="ntfy users the manager does not manage" flush>
        {!unmanaged.data ? (
          <Loading error={unmanaged.error} />
        ) : unmanaged.data.length === 0 ? (
          <div className="empty">None. Every regular ntfy user is managed here.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>ntfy username</th>
                  <th>Current access in ntfy</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {unmanaged.data.map((u) => (
                  <tr key={u.username}>
                    <td className="mono">{u.username}</td>
                    <td>
                      {u.grants.length === 0 ? (
                        <span className="muted">No grants</span>
                      ) : (
                        u.grants.map((gr) => (
                          <div key={gr.topic} className="small">
                            <span className="mono">{gr.topic}</span> <Badge value={gr.permission} kind={gr.permission === "read-only" ? "ok" : "warn"} />
                          </div>
                        ))
                      )}
                    </td>
                    <td className="actions">
                      <button className="btn small" onClick={() => setAdopting(u)}>
                        Adopt
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {runs.data && runs.data.length > 1 && (
        <Card title="Earlier runs" flush>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Started</th>
                  <th>Trigger</th>
                  <th>Mode</th>
                  <th className="num">Repaired</th>
                  <th className="num">Reported</th>
                  <th>Result</th>
                </tr>
              </thead>
              <tbody>
                {runs.data.map((r) => (
                  <tr key={r.id} className="clickable" onClick={() => (setSelected(r.id), window.scrollTo({ top: 0 }))}>
                    <td>{when(r.started_at)}</td>
                    <td>{r.trigger}</td>
                    <td>{r.mode}</td>
                    <td className="num">{r.repaired}</td>
                    <td className="num">{r.reported}</td>
                    <td>{r.ok ? <Badge value="ok" /> : <Badge value="failed" kind="bad" />}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}

      {adopting && <AdoptModal user={adopting} onClose={() => setAdopting(null)} onAdopted={(u) => navigate(`/users/${u.id}`)} />}
    </Page>
  );
}

function AdoptModal({ user, onClose, onAdopted }: { user: UnmanagedUser; onClose: () => void; onAdopted: (u: User) => void }) {
  const toast = useToast();
  const [name, setName] = useState(user.username);
  const keep = user.grants.filter((g) => (g.permission === "read-only" || g.permission === "read-write") && /^[-_A-Za-z0-9]{1,64}$/.test(g.topic));
  const drop = user.grants.filter((g) => !keep.includes(g) && g.permission !== "deny-all");
  return (
    <Modal title={`Adopt ${user.username}`} onClose={onClose}>
      <Form
        submit="Adopt user"
        onCancel={onClose}
        onSubmit={async () => {
          const r = await api<{ user: User; changes: string[] }>("POST", "/reconcile/adopt", { username: user.username, name });
          toast(`Adopted. ${r.changes.length} change(s) made; see the audit log for details.`);
          onAdopted(r.user);
        }}
      >
        <p>
          The manager takes over this ntfy account. The password stays as it is, so the user notices nothing unless their access changes as
          listed below.
        </p>
        <Field label="Name">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} required />
        </Field>
        {keep.length > 0 && (
          <div className="notice ok" style={{ marginBottom: 10 }}>
            <strong>Kept as read-only, and imported as topics:</strong>
            <ul>
              {keep.map((g) => (
                <li key={g.topic} className="mono">
                  {g.topic}
                  {g.permission === "read-write" && " (write access removed)"}
                </li>
              ))}
            </ul>
          </div>
        )}
        {drop.length > 0 && (
          <div className="notice warn" style={{ marginBottom: 10 }}>
            <strong>Removed, because the manager only issues read access to single topics:</strong>
            <ul>
              {drop.map((g) => (
                <li key={g.topic} className="mono">
                  {g.topic} ({g.permission})
                </li>
              ))}
            </ul>
          </div>
        )}
      </Form>
    </Modal>
  );
}
