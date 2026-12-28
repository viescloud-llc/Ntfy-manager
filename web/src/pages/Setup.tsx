import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, get, type ConnInput, type ConnReport, type NtfyAuth, type NtfySettings } from "../api";
import { Field, Form, errorText } from "../ui";

function Shell({ step, children, wide }: { step?: 1 | 2; children: ReactNode; wide?: boolean }) {
  return (
    <div className="center-page">
      <div className={"center-card" + (wide ? " wide" : "")}>
        <div className="brand" style={{ paddingLeft: 0 }}>
          <span className="brand-mark">N</span> ntfy-manager
        </div>
        {step && (
          <div className="steps">
            <span className={step === 1 ? "on" : ""}>1. Admin account</span>
            <span>›</span>
            <span className={step === 2 ? "on" : ""}>2. ntfy connection</span>
          </div>
        )}
        <div className="card">
          <div className="card-body">{children}</div>
        </div>
      </div>
    </div>
  );
}

export function SetupAdmin() {
  const qc = useQueryClient();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [repeat, setRepeat] = useState("");
  return (
    <Shell step={1}>
      <h1>Create the admin account</h1>
      <p className="muted" style={{ margin: "6px 0 16px" }}>
        This is a new installation. The first account created here becomes the administrator, and this page is then closed for good.
      </p>
      <Form
        submit="Create account"
        onSubmit={async () => {
          if (password !== repeat) throw new Error("The two passwords do not match.");
          await api("POST", "/setup", { username, password });
          await qc.invalidateQueries();
        }}
      >
        <Field label="Username">
          <input type="text" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" autoFocus required />
        </Field>
        <Field label="Password" hint="At least 10 characters.">
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" minLength={10} required />
        </Field>
        <Field label="Repeat password">
          <input type="password" value={repeat} onChange={(e) => setRepeat(e.target.value)} autoComplete="new-password" required />
        </Field>
      </Form>
    </Shell>
  );
}

export function Login() {
  const qc = useQueryClient();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  return (
    <Shell>
      <h1 style={{ marginBottom: 16 }}>Sign in</h1>
      <Form
        submit="Sign in"
        onSubmit={async () => {
          await api("POST", "/login", { username, password });
          await qc.invalidateQueries();
        }}
      >
        <Field label="Username">
          <input type="text" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" autoFocus required />
        </Field>
        <Field label="Password">
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" required />
        </Field>
      </Form>
    </Shell>
  );
}

export function SetupNtfy({ onSkip }: { onSkip: () => void }) {
  return (
    <Shell step={2} wide>
      <h1>Connect to ntfy</h1>
      <p className="muted" style={{ margin: "6px 0 16px" }}>
        The manager needs an ntfy admin login to create users and grants. The credentials are encrypted with <code>APP_SECRET</code> before
        they are stored.
      </p>
      <NtfyConnectionForm />
      <div style={{ marginTop: 12, textAlign: "center" }}>
        <button className="btn link" onClick={onSkip}>
          Skip for now
        </button>
      </div>
    </Shell>
  );
}

function AuthFields({ value, onChange, kind }: { value: NtfyAuth; onChange: (v: NtfyAuth) => void; kind: string }) {
  const [useToken, setUseToken] = useState(false);
  return (
    <>
      <div className="row" style={{ marginBottom: 10 }}>
        <label className="check">
          <input type="radio" checked={!useToken} onChange={() => (setUseToken(false), onChange({}))} /> Username and password
        </label>
        <label className="check">
          <input type="radio" checked={useToken} onChange={() => (setUseToken(true), onChange({}))} /> Access token
        </label>
      </div>
      {useToken ? (
        <Field label={`${kind} access token`}>
          <input type="password" value={value.token ?? ""} placeholder="tk_…" autoComplete="off" onChange={(e) => onChange({ token: e.target.value.trim() })} />
        </Field>
      ) : (
        <div className="inline-fields">
          <Field label={`${kind} username`}>
            <input type="text" value={value.username ?? ""} autoComplete="off" onChange={(e) => onChange({ ...value, username: e.target.value.trim() })} />
          </Field>
          <Field label={`${kind} password`}>
            <input type="password" value={value.password ?? ""} autoComplete="off" onChange={(e) => onChange({ ...value, password: e.target.value })} />
          </Field>
        </div>
      )}
    </>
  );
}

export function Report({ report }: { report: ConnReport }) {
  return (
    <div className="stack" style={{ gap: 8, marginBottom: 14 }}>
      {report.errors.length > 0 && (
        <div className="notice bad">
          <strong>Not working</strong>
          <ul>
            {report.errors.map((e) => (
              <li key={e}>{e}</li>
            ))}
          </ul>
        </div>
      )}
      {report.ok && (
        <div className="notice ok">
          Connected as admin <strong>{report.admin_username}</strong>. ntfy has {Math.max(0, report.user_count - 1)} user account(s); default
          access is <strong>{report.default_access || "unknown"}</strong>.
        </div>
      )}
      {report.warnings.length > 0 && (
        <div className="notice warn">
          <strong>Needs attention</strong>
          <ul>
            {report.warnings.map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

/** The ntfy connection form, used by the wizard and by Settings. */
export function NtfyConnectionForm({ onSaved }: { onSaved?: () => void }) {
  const qc = useQueryClient();
  const current = useQuery({
    queryKey: ["settings", "ntfy"],
    queryFn: () => get<{ settings: NtfySettings | null; secret_mismatch: boolean; publisher_account: string; tested_version: string }>("/settings/ntfy"),
  });
  const existing = current.data?.secret_mismatch ? null : current.data?.settings;
  const [baseURL, setBaseURL] = useState<string | null>(null);
  const [publicURL, setPublicURL] = useState<string | null>(null);
  const [admin, setAdmin] = useState<NtfyAuth>({});
  const [mode, setMode] = useState<ConnInput["publisher_mode"] | null>(null);
  const [publisher, setPublisher] = useState<NtfyAuth>({});
  const [report, setReport] = useState<ConnReport | null>(null);
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState("");

  if (!current.data) return <div className="empty">Loading…</div>;
  const publisherMode = mode ?? (existing ? "keep" : "auto");
  const input: ConnInput = {
    base_url: baseURL ?? existing?.base_url ?? "",
    public_url: publicURL ?? (existing && existing.public_url !== existing.base_url ? existing.public_url : ""),
    admin,
    publisher_mode: publisherMode,
    publisher,
  };

  const test = async () => {
    setTesting(true);
    setTestError("");
    try {
      setReport(await api<ConnReport>("POST", "/settings/ntfy/test", input));
    } catch (e) {
      setTestError(errorText(e));
    } finally {
      setTesting(false);
    }
  };

  return (
    <Form
      submit="Save connection"
      onSubmit={async () => {
        const rep = await api<ConnReport>("PUT", "/settings/ntfy", input);
        setReport(rep);
        if (!rep.ok) throw new Error("The connection was not saved. Fix the problems listed above.");
        setAdmin({});
        setPublisher({});
        setMode(null);
        await qc.invalidateQueries();
        onSaved?.();
      }}
    >
      <Field label="ntfy server URL" hint="Where the manager reaches ntfy. An internal address works, e.g. http://ntfy:80.">
        <input type="url" value={input.base_url} placeholder="https://ntfy.example.com" onChange={(e) => setBaseURL(e.target.value)} required />
      </Field>
      <Field label="Public ntfy URL (optional)" hint="What subscribers enter in the ntfy app, if it differs from the URL above.">
        <input type="url" value={input.public_url} placeholder="https://ntfy.example.com" onChange={(e) => setPublicURL(e.target.value)} />
      </Field>

      <div className="field">
        <span className="label">ntfy admin login</span>
        <div className="hint" style={{ marginBottom: 6 }}>
          {existing
            ? `Currently connected as ${existing.admin_username}. Leave these empty to keep the stored login.`
            : "An ntfy user with the admin role, created with: ntfy user add --role=admin <name>"}
        </div>
        <AuthFields value={admin} onChange={setAdmin} kind="Admin" />
      </div>

      <div className="field">
        <span className="label">Publishing account</span>
        <div className="hint" style={{ marginBottom: 6 }}>
          Messages are forwarded to ntfy with a separate account that can only write, never read.
        </div>
        {existing && (
          <label className="check">
            <input type="radio" checked={publisherMode === "keep"} onChange={() => setMode("keep")} />
            <span>
              Keep using <code>{existing.publisher_username}</code>
            </span>
          </label>
        )}
        <label className="check">
          <input type="radio" checked={publisherMode === "auto"} onChange={() => setMode("auto")} />
          <span>
            Create and manage it for me as <code>{current.data.publisher_account}</code> (recommended)
          </span>
        </label>
        <label className="check" style={{ marginBottom: 8 }}>
          <input type="radio" checked={publisherMode === "manual"} onChange={() => setMode("manual")} />
          <span>Use an existing non-admin ntfy user</span>
        </label>
        {publisherMode === "manual" && <AuthFields value={publisher} onChange={setPublisher} kind="Publisher" />}
      </div>

      {testError && (
        <div className="notice bad" style={{ marginBottom: 12 }}>
          {testError}
        </div>
      )}
      {report && <Report report={report} />}
      <div className="row" style={{ marginBottom: 8 }}>
        <button type="button" className="btn" onClick={test} disabled={testing}>
          {testing ? "Testing…" : "Test connection"}
        </button>
        <span className="muted small">Testing changes nothing. Verified against ntfy {current.data.tested_version}.</span>
      </div>
    </Form>
  );
}
