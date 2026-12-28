import { Fragment, useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { get, type AuditEntry } from "../api";
import { Badge, Card, Loading, Page, when } from "../ui";

interface AuditPage {
  entries: AuditEntry[];
  more: boolean;
}

const categories: [string, string][] = [
  ["", "All actions"],
  ["publish", "Publishing"],
  ["user", "Users"],
  ["grant", "Read grants"],
  ["topic", "Topics"],
  ["publisher", "Publishers"],
  ["permission", "Publish permissions"],
  ["rule", "Rules"],
  ["reconcile", "Reconcile"],
  ["settings", "Settings"],
  ["admin", "Admins"],
];

export function Audit() {
  const [q, setQ] = useState("");
  const [result, setResult] = useState("");
  const [actorType, setActorType] = useState("");
  const [action, setAction] = useState("");
  const [open, setOpen] = useState<number | null>(null);

  const query = useInfiniteQuery({
    queryKey: ["audit", q, result, actorType, action],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => {
      const params = new URLSearchParams({ q, result, actor_type: actorType, action, limit: "50" });
      if (pageParam) params.set("before", String(pageParam));
      return get<AuditPage>("/audit?" + params);
    },
    getNextPageParam: (last) => (last.more ? last.entries[last.entries.length - 1].id : undefined),
  });
  const entries = query.data?.pages.flatMap((p) => p.entries) ?? [];

  return (
    <Page title="Audit log" intro="Who published or changed what, when, and with what result. Entries cannot be edited. Message content is not recorded unless that is switched on in Settings.">
      <Card flush>
        <div className="card-body inline-fields" style={{ borderBottom: "1px solid var(--border)" }}>
          <input type="search" placeholder="Search name, action or IP…" value={q} onChange={(e) => setQ(e.target.value)} aria-label="Search" />
          <select value={action} onChange={(e) => setAction(e.target.value)} aria-label="Action">
            {categories.map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
          <select value={result} onChange={(e) => setResult(e.target.value)} aria-label="Result">
            <option value="">Any result</option>
            <option value="ok">ok</option>
            <option value="rejected">rejected</option>
            <option value="pending">pending</option>
            <option value="error">error</option>
          </select>
          <select value={actorType} onChange={(e) => setActorType(e.target.value)} aria-label="Actor">
            <option value="">Anyone</option>
            <option value="admin">Admins</option>
            <option value="publisher">Publishers</option>
            <option value="system">System</option>
            <option value="anonymous">Unauthenticated</option>
          </select>
        </div>
        {!query.data ? (
          <Loading error={query.error} />
        ) : entries.length === 0 ? (
          <div className="empty">No entries match.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>When</th>
                  <th>Who</th>
                  <th>Action</th>
                  <th>Target</th>
                  <th>Result</th>
                  <th>From</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((e) => (
                  <Fragment key={e.id}>
                    <tr className="clickable" onClick={() => setOpen(open === e.id ? null : e.id)}>
                      <td style={{ whiteSpace: "nowrap" }}>{when(e.ts)}</td>
                      <td>
                        {e.actor_name || "—"} <span className="muted small">{e.actor_type}</span>
                      </td>
                      <td className="mono">{e.action}</td>
                      <td>{e.target_name}</td>
                      <td>
                        <Badge value={e.result} />
                        {e.detail?.reason && <div className="muted small">{String(e.detail.reason)}</div>}
                      </td>
                      <td className="mono">{e.ip}</td>
                    </tr>
                    {open === e.id && (
                      <tr>
                        <td colSpan={6} style={{ background: "var(--surface-2)" }}>
                          <pre>{JSON.stringify(e.detail, null, 2)}</pre>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {query.hasNextPage && (
          <div className="card-body" style={{ textAlign: "center", borderTop: "1px solid var(--border)" }}>
            <button className="btn" onClick={() => query.fetchNextPage()} disabled={query.isFetchingNextPage}>
              {query.isFetchingNextPage ? "Loading…" : "Load older entries"}
            </button>
          </div>
        )}
      </Card>
    </Page>
  );
}
