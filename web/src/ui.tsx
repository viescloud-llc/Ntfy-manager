import { cloneElement, createContext, isValidElement, useCallback, useContext, useEffect, useId, useState, type FormEvent, type ReactElement, type ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ApiError, api, type Meta, type Sender, type SubscribeInfo } from "./api";

// ---- toasts ----

interface Toast {
  id: number;
  text: string;
  bad: boolean;
}

const ToastContext = createContext<(text: string, bad?: boolean) => void>(() => {});

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const push = useCallback((text: string, bad = false) => {
    const id = Date.now() + Math.random();
    setToasts((t) => [...t, { id, text, bad }]);
    setTimeout(() => setToasts((t) => t.filter((x) => x.id !== id)), bad ? 9000 : 3500);
  }, []);
  return (
    <ToastContext.Provider value={push}>
      {children}
      <div className="toasts" role="status" aria-live="polite">
        {toasts.map((t) => (
          <div key={t.id} className={"toast" + (t.bad ? " bad" : "")}>
            {t.text}
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

export const useToast = () => useContext(ToastContext);

export function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/**
 * A mutation that refreshes all cached data afterwards and reports failures as a toast.
 * Data is refreshed on failure too, because a "pending" failure still changed what is recorded.
 */
export function useAction<TArgs = void, TResult = unknown>(
  fn: (args: TArgs) => Promise<TResult>,
  opts: { success?: string; onSuccess?: (result: TResult) => void } = {},
) {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: fn,
    onSuccess: (result) => {
      if (opts.success) toast(opts.success);
      opts.onSuccess?.(result);
    },
    onError: (e) => toast(errorText(e), true),
    onSettled: () => qc.invalidateQueries(),
  });
}

// ---- layout pieces ----

export function Page({ title, intro, actions, children }: { title: ReactNode; intro?: ReactNode; actions?: ReactNode; children: ReactNode }) {
  return (
    <>
      <div className="page-head">
        <div>
          <h1>{title}</h1>
          {intro && <p>{intro}</p>}
        </div>
        {actions && <div className="row">{actions}</div>}
      </div>
      <div className="stack">{children}</div>
    </>
  );
}

export function Card({ title, actions, children, flush }: { title?: ReactNode; actions?: ReactNode; children: ReactNode; flush?: boolean }) {
  return (
    <section className="card">
      {(title || actions) && (
        <div className="card-head">
          <h2>{title}</h2>
          {actions && <div className="row">{actions}</div>}
        </div>
      )}
      {flush ? children : <div className="card-body">{children}</div>}
    </section>
  );
}

export function Loading({ error }: { error?: unknown }) {
  if (error) return <div className="notice bad">{errorText(error)}</div>;
  return <div className="empty">Loading…</div>;
}

export function Modal({ title, onClose, children, wide }: { title: string; onClose: () => void; children: ReactNode; wide?: boolean }) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className={"modal" + (wide ? " wide" : "")} role="dialog" aria-modal="true" aria-label={title}>
        <div className="modal-head">
          <h2>{title}</h2>
          <button className="btn small" onClick={onClose} aria-label="Close">
            ✕
          </button>
        </div>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  );
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  const id = useId();
  // A single form control gets an id so the label can point at it. Anything else
  // (a read-only value, a group of controls) gets a plain caption.
  const isControl = isValidElement(children) && typeof children.type === "string" && ["input", "select", "textarea"].includes(children.type);
  return (
    <div className="field">
      {isControl ? (
        <label className="label" htmlFor={id}>
          {label}
        </label>
      ) : (
        <span className="label">{label}</span>
      )}
      {isControl ? cloneElement(children as ReactElement<{ id?: string }>, { id }) : children}
      {hint && <div className="hint">{hint}</div>}
    </div>
  );
}

export function Check({ checked, onChange, children }: { checked: boolean; onChange: (v: boolean) => void; children: ReactNode }) {
  return (
    <label className="check">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>{children}</span>
    </label>
  );
}

/** A form that shows the submit error inline and disables its button while saving. */
export function Form({
  onSubmit,
  submit,
  onCancel,
  children,
  danger,
}: {
  onSubmit: () => Promise<unknown>;
  submit: string;
  onCancel?: () => void;
  children: ReactNode;
  danger?: boolean;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const qc = useQueryClient();
  const handle = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      await onSubmit();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
      qc.invalidateQueries();
    }
  };
  return (
    <form onSubmit={handle}>
      {children}
      {error && (
        <div className="notice bad" style={{ marginBottom: 12 }}>
          {error}
        </div>
      )}
      <div className="form-actions">
        {onCancel && (
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
        )}
        <button type="submit" className={"btn " + (danger ? "danger" : "primary")} disabled={busy}>
          {busy ? "Working…" : submit}
        </button>
      </div>
    </form>
  );
}

const badgeKinds: Record<string, string> = {
  active: "ok",
  ok: "ok",
  disabled: "",
  pending: "warn",
  pending_create: "warn",
  pending_grant: "warn",
  pending_revoke: "warn",
  pending_delete: "warn",
  deleting: "warn",
  rejected: "warn",
  warning: "warn",
  error: "bad",
  critical: "bad",
  info: "info",
};

export function Badge({ value, kind }: { value: string; kind?: string }) {
  return <span className={"badge " + (kind ?? badgeKinds[value] ?? "")}>{value.replace(/_/g, " ")}</span>;
}

export function CopyButton({ text, label = "Copy" }: { text: string; label?: string }) {
  const [done, setDone] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Clipboard access needs HTTPS; fall back to a temporary text area.
      const ta = document.createElement("textarea");
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
    }
    setDone(true);
    setTimeout(() => setDone(false), 1500);
  };
  return (
    <button type="button" className="btn small" onClick={copy}>
      {done ? "Copied" : label}
    </button>
  );
}

export function Secret({ value }: { value: string }) {
  return (
    <div className="secret">
      <code>{value}</code>
      <CopyButton text={value} />
    </div>
  );
}

/** Shows a credential exactly once, with what the subscriber needs to enter in the ntfy app. */
export function CredentialModal({
  title,
  onClose,
  username,
  password,
  token,
  subscribe,
}: {
  title: string;
  onClose: () => void;
  username: string;
  password?: string;
  token?: string;
  subscribe?: SubscribeInfo;
}) {
  return (
    <Modal title={title} onClose={onClose}>
      <div className="notice warn" style={{ marginBottom: 14 }}>
        Copy this now. It is not stored and cannot be shown again; if it is lost, issue a new one.
      </div>
      {subscribe?.ntfy_url && (
        <Field label="ntfy server">
          <Secret value={subscribe.ntfy_url} />
        </Field>
      )}
      <Field label="Username">
        <Secret value={username} />
      </Field>
      {password && (
        <Field label="Password">
          <Secret value={password} />
        </Field>
      )}
      {token && (
        <Field label="Access token" hint="In the ntfy app, add the user under Settings → Manage users, or use this token as the password with an empty username.">
          <Secret value={token} />
        </Field>
      )}
      <div className="form-actions">
        <button className="btn primary" onClick={onClose}>
          I have copied it
        </button>
      </div>
    </Modal>
  );
}

export function when(ts: string | null | undefined): string {
  if (!ts) return "—";
  const d = new Date(ts);
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

export function ago(ts: string | null | undefined): string {
  if (!ts) return "never";
  const s = Math.max(0, (Date.now() - new Date(ts).getTime()) / 1000);
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

/** Converts a datetime-local input value to an ISO string, or null when empty. */
export function localToISO(v: string): string | null {
  return v ? new Date(v).toISOString() : null;
}

export function isoToLocal(v: string | null): string {
  if (!v) return "";
  const d = new Date(v);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// ---- sender visibility editor ----

const senderLabels: Record<string, string> = {
  hidden: "Hidden (audit log only)",
  tag: "Add a tag",
  title_prefix: "Prefix the title",
  title_suffix: "Append to the title",
  body_header: "Line above the message",
  body_footer: "Line below the message",
  custom: "Custom templates",
};

export function describeSender(s: Sender | null | undefined, inheritText = "Inherit"): string {
  if (!s || !s.mode) return inheritText;
  return senderLabels[s.mode] ?? s.mode;
}

/**
 * Edits how the publisher is shown to subscribers. With allowInherit, null means
 * "use the setting from the level above".
 */
export function SenderEditor({
  value,
  onChange,
  meta,
  allowInherit,
  inheritLabel = "Inherit",
}: {
  value: Sender | null;
  onChange: (v: Sender | null) => void;
  meta?: Meta;
  allowInherit?: boolean;
  inheritLabel?: string;
}) {
  const mode = value?.mode ?? "";
  const defaults = Object.fromEntries((meta?.sender_modes ?? []).map((m) => [m.mode, m.default_template]));
  const placeholders = (
    <>
      Placeholders: <code>{"{publisher}"}</code> <code>{"{topic}"}</code> <code>{"{title}"}</code> <code>{"{message}"}</code>
    </>
  );
  return (
    <>
      <Field label="Show the sender to subscribers">
        <select value={mode} onChange={(e) => onChange(e.target.value ? { mode: e.target.value } : null)}>
          {allowInherit && <option value="">{inheritLabel}</option>}
          {Object.keys(senderLabels).map((m) => (
            <option key={m} value={m}>
              {senderLabels[m]}
            </option>
          ))}
        </select>
      </Field>
      {value && mode !== "hidden" && mode !== "custom" && mode !== "" && (
        <Field label="Text" hint={placeholders}>
          <input
            type="text"
            value={value.template ?? ""}
            placeholder={JSON.stringify(defaults[mode] ?? "").slice(1, -1)}
            onChange={(e) => onChange({ ...value, template: e.target.value })}
          />
        </Field>
      )}
      {value && mode === "custom" && (
        <>
          <Field label="Title template" hint="Leave empty to keep the publisher's title.">
            <input type="text" value={value.title ?? ""} placeholder="[{publisher}] {title}" onChange={(e) => onChange({ ...value, title: e.target.value })} />
          </Field>
          <Field label="Message template" hint="Leave empty to keep the publisher's message.">
            <textarea value={value.message ?? ""} placeholder={"{message}\n\n— {publisher}"} onChange={(e) => onChange({ ...value, message: e.target.value })} />
          </Field>
          <Field label="Extra tag" hint={placeholders}>
            <input type="text" value={value.tag ?? ""} placeholder="from-{publisher}" onChange={(e) => onChange({ ...value, tag: e.target.value })} />
          </Field>
        </>
      )}
    </>
  );
}

/** Asks for confirmation, runs the request, and reports the outcome. */
export function useConfirmedDelete() {
  const qc = useQueryClient();
  const toast = useToast();
  return async (question: string, path: string, after?: () => void) => {
    if (!window.confirm(question)) return;
    try {
      await api("DELETE", path);
      after?.();
    } catch (e) {
      // A pending deletion is recorded and will finish on its own; say so rather than hide it.
      toast(errorText(e), true);
      if (e instanceof ApiError && e.pending) after?.();
    } finally {
      qc.invalidateQueries();
    }
  };
}
