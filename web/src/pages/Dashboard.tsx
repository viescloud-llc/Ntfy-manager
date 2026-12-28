import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { get, type AuditEntry, type Dashboard as DashboardData } from "../api";
import { Badge, Card, Loading, Page, ago } from "../ui";

export function Dashboard() {
  const q = useQuery({ queryKey: ["dashboard"], queryFn: () => get<DashboardData>("/dashboard"), refetchInterval: 30_000 });
  if (!q.data) return <Loading error={q.error} />;
  const { counts, ntfy, last_reconcile: run, recent } = q.data;
  const open = run ? run.findings.filter((f) => !f.repaired && f.severity !== "info") : [];

  const stats: [string, number, string][] = [
    ["Users", counts.users, "/users"],
    ["Topics", counts.topics, "/topics"],
    ["Publishers", counts.publishers, "/publishers"],
    ["Active rules", counts.rules, "/rules"],
    ["Delivered, 24 h", counts.published_24h, "/audit"],
    ["Refused, 24 h", counts.rejected_24h, "/audit"],
  ];

  return (
    <Page title="Dashboard">
      <div className="stats">
        {stats.map(([label, value, to]) => (
          <Link key={label} to={to} className="card stat" style={{ color: "inherit", textDecoration: "none" }}>
            <div className="value">{value}</div>
            <div className="label">{label}</div>
          </Link>
        ))}
      </div>

      <div className="grid-2">
        <Card title="ntfy server">
          <dl className="kv">
            <dt>Status</dt>
            <dd>{!ntfy.configured ? <Badge value="not configured" kind="warn" /> : ntfy.reachable ? <Badge value="reachable" kind="ok" /> : <Badge value="unreachable" kind="bad" />}</dd>
            {ntfy.base_url && (
              <>
                <dt>Address</dt>
                <dd className="mono">{ntfy.base_url}</dd>
              </>
            )}
            <dt>Waiting to be applied</dt>
            <dd>
              {counts.pending === 0 ? (
                "Nothing"
              ) : (
                <>
                  <Badge value={`${counts.pending} change(s)`} kind="warn" /> <span className="muted">retried every 30 seconds</span>
                </>
              )}
            </dd>
          </dl>
          {ntfy.error && (
            <div className="notice bad" style={{ marginTop: 12 }}>
              {ntfy.error}
            </div>
          )}
        </Card>

        <Card title="Last reconcile" actions={<Link to="/reconcile">Details</Link>}>
          {!run ? (
            <span className="muted">No run yet.</span>
          ) : (
            <>
              <dl className="kv">
                <dt>Ran</dt>
                <dd>
                  {ago(run.started_at)} ({run.trigger}, {run.mode} mode)
                </dd>
                <dt>Result</dt>
                <dd>
                  {!run.ok ? <Badge value="failed" kind="bad" /> : open.length ? <Badge value={`${open.length} open`} kind="warn" /> : <Badge value="in sync" kind="ok" />}
                  {run.repaired > 0 && <span className="muted"> · {run.repaired} repaired</span>}
                </dd>
              </dl>
              {!run.ok && (
                <div className="notice bad" style={{ marginTop: 12 }}>
                  {run.error}
                </div>
              )}
              {open.slice(0, 3).map((f, i) => (
                <div key={i} className={"notice " + (f.severity === "critical" ? "bad" : "warn")} style={{ marginTop: 8 }}>
                  <strong>{f.subject}:</strong> {f.detail}
                </div>
              ))}
            </>
          )}
        </Card>
      </div>

      <Card title="Recent activity" actions={<Link to="/audit">Full audit log</Link>} flush>
        <ActivityTable entries={recent} />
      </Card>
    </Page>
  );
}

export function ActivityTable({ entries }: { entries: AuditEntry[] }) {
  if (entries.length === 0) return <div className="empty">Nothing recorded yet.</div>;
  return (
    <div className="table-wrap">
      <table>
        <thead>
          <tr>
            <th>When</th>
            <th>Who</th>
            <th>Action</th>
            <th>Target</th>
            <th>Result</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((e) => (
            <tr key={e.id}>
              <td className="muted" style={{ whiteSpace: "nowrap" }}>
                {ago(e.ts)}
              </td>
              <td>{e.actor_name || <span className="muted">{e.actor_type}</span>}</td>
              <td className="mono">{e.action}</td>
              <td>{e.target_name}</td>
              <td>
                <Badge value={e.result} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
