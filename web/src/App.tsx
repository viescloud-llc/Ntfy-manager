import { useEffect, useState } from "react";
import { NavLink, Navigate, Route, Routes } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, get, type AppState, type Dashboard as DashboardData } from "./api";
import { Loading } from "./ui";
import { Login, SetupAdmin, SetupNtfy } from "./pages/Setup";
import { Dashboard } from "./pages/Dashboard";
import { UserDetail, Users } from "./pages/Users";
import { TopicDetail, Topics } from "./pages/Topics";
import { PublisherDetail, Publishers } from "./pages/Publishers";
import { Rules } from "./pages/Rules";
import { Templates } from "./pages/Templates";
import { Audit } from "./pages/Audit";
import { Reconcile } from "./pages/Reconcile";
import { Settings } from "./pages/Settings";

const nav = [
  ["/", "Dashboard"],
  ["/users", "Users"],
  ["/topics", "Topics"],
  ["/publishers", "Publishers"],
  ["/templates", "Templates"],
  ["/rules", "Rules"],
  ["/audit", "Audit log"],
  ["/reconcile", "Reconcile"],
  ["/settings", "Settings"],
] as const;

export function App() {
  const qc = useQueryClient();
  const state = useQuery({ queryKey: ["state"], queryFn: () => get<AppState>("/state") });
  const [skippedNtfy, setSkippedNtfy] = useState(false);

  // Any request that finds the session gone sends the user back to the login page.
  useEffect(() => {
    const onUnauthorized = () => qc.invalidateQueries({ queryKey: ["state"] });
    window.addEventListener("nm-unauthorized", onUnauthorized);
    return () => window.removeEventListener("nm-unauthorized", onUnauthorized);
  }, [qc]);

  if (!state.data) {
    return (
      <div className="center-page">
        <Loading error={state.error} />
      </div>
    );
  }
  const s = state.data;
  if (s.setup_required) return <SetupAdmin />;
  if (!s.authenticated) return <Login />;
  if (!s.ntfy_configured && !s.secret_mismatch && !skippedNtfy) return <SetupNtfy onSkip={() => setSkippedNtfy(true)} />;

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="brand">
          <span className="brand-mark">N</span> ntfy-manager
        </div>
        {nav.map(([to, label]) => (
          <NavLink key={to} to={to} end={to === "/"} className={({ isActive }) => "nav-link" + (isActive ? " active" : "")}>
            {label}
            {to === "/reconcile" && <PendingDot />}
          </NavLink>
        ))}
        <div className="sidebar-foot">
          <div>
            Signed in as <strong>{s.admin?.username}</strong>
          </div>
          <button
            className="btn link"
            onClick={async () => {
              await api("POST", "/logout");
              // A full reload drops every cached response along with the session.
              window.location.assign("/");
            }}
          >
            Sign out
          </button>
          <div className="muted" style={{ marginTop: 6 }}>
            {s.version}
          </div>
        </div>
      </aside>
      <main className="main">
        {s.secret_mismatch && (
          <div className="notice bad" style={{ marginBottom: 16 }}>
            <strong>APP_SECRET has changed.</strong> The stored ntfy credentials cannot be decrypted, so nothing can be sent to ntfy. Enter the
            ntfy connection again under <NavLink to="/settings">Settings</NavLink>. Users will each need one password reset before new access
            tokens can be issued.
          </div>
        )}
        {!s.ntfy_configured && !s.secret_mismatch && (
          <div className="notice warn" style={{ marginBottom: 16 }}>
            The ntfy connection is not set up yet. Users, grants and publishing will not work until it is.{" "}
            <NavLink to="/settings">Open Settings</NavLink>
          </div>
        )}
        <Routes>
          <Route path="/" element={<Dashboard />} />
          <Route path="/users" element={<Users />} />
          <Route path="/users/:id" element={<UserDetail />} />
          <Route path="/topics" element={<Topics />} />
          <Route path="/topics/:id" element={<TopicDetail />} />
          <Route path="/publishers" element={<Publishers />} />
          <Route path="/publishers/:id" element={<PublisherDetail />} />
          <Route path="/templates" element={<Templates />} />
          <Route path="/rules" element={<Rules />} />
          <Route path="/audit" element={<Audit />} />
          <Route path="/reconcile" element={<Reconcile />} />
          <Route path="/settings" element={<Settings />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Routes>
      </main>
    </div>
  );
}

/** Marks the Reconcile link when the last run found something that was not repaired. */
function PendingDot() {
  const dash = useQuery({ queryKey: ["dashboard"], queryFn: () => get<DashboardData>("/dashboard"), refetchInterval: 30_000 });
  const run = dash.data?.last_reconcile;
  const open = run ? run.findings.filter((f) => !f.repaired && f.severity !== "info").length + (run.ok ? 0 : 1) : 0;
  return open > 0 ? <span className="badge warn">{open}</span> : null;
}
