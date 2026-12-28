// Types and the fetch wrapper for the admin API.

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    /** The change is recorded and will be retried, but ntfy has not applied it yet. */
    public pending = false,
  ) {
    super(message);
  }
}

export async function api<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  let resp: Response;
  try {
    resp = await fetch("/api" + path, {
      method,
      credentials: "same-origin",
      headers: { "X-Requested-With": "ntfy-manager", ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(0, "Cannot reach the ntfy-manager server.");
  }
  let data: any = null;
  try {
    data = await resp.json();
  } catch {
    /* empty or non-JSON body */
  }
  if (!resp.ok) {
    if (resp.status === 401 && path !== "/login") {
      window.dispatchEvent(new Event("nm-unauthorized"));
    }
    throw new ApiError(resp.status, data?.error || `Request failed (HTTP ${resp.status})`, !!data?.pending);
  }
  return data as T;
}

export const get = <T>(path: string) => api<T>("GET", path);

export interface Sender {
  mode: string;
  template?: string;
  title?: string;
  message?: string;
  tag?: string;
}

export interface AppState {
  setup_required: boolean;
  authenticated: boolean;
  version: string;
  ntfy_tested_version: string;
  admin?: Admin;
  ntfy_configured?: boolean;
  secret_mismatch?: boolean;
}

export interface Admin {
  id: string;
  username: string;
  created_at: string;
  last_login_at: string | null;
}

export interface User {
  id: string;
  name: string;
  ntfy_username: string;
  note: string;
  origin: "managed" | "adopted";
  status: "pending_create" | "active" | "pending_delete";
  needs_reset: boolean;
  can_issue_tokens: boolean;
  sync_attempts: number;
  last_error: string;
  created_at: string;
  grant_count: number;
}

export interface UserToken {
  id: string;
  label: string;
  hint: string;
  expires_at: string | null;
  created_at: string;
}

export interface Topic {
  id: string;
  name: string;
  ntfy_name: string;
  description: string;
  owner: string;
  origin: "generated" | "imported";
  status: "active" | "disabled" | "deleting";
  default_title: boolean;
  sender: Sender | null;
  created_at: string;
  subscribers: number;
  publishers: number;
  public_read: boolean;
  public_read_synced: boolean;
  public_read_error: string;
  public_write: boolean;
  direct_write: "off" | "users" | "everyone";
  default_template_id: string | null;
  require_template: boolean;
}

export interface TemplateVariable {
  name: string;
  required: boolean;
  default: string;
  description: string;
}

export interface Template {
  id: string;
  name: string;
  description: string;
  /** null for a template every topic can use. */
  topic_id: string | null;
  topic_name: string | null;
  syntax: "simple" | "advanced";
  title: string;
  message: string;
  priority: string;
  tags: string;
  click: string;
  icon: string;
  attach: string;
  actions: string;
  markdown: boolean;
  variables: TemplateVariable[];
  sample: Record<string, unknown>;
  enabled: boolean;
  created_at: string;
}

export interface Rendered {
  title: string;
  message: string;
  priority: number;
  tags: string[];
  click: string;
  icon: string;
  attach: string;
  actions: string;
  markdown: boolean;
}

export interface Grant {
  user_id: string;
  topic_id: string;
  status: "pending_grant" | "active" | "pending_revoke";
  last_error: string;
  user_name: string;
  ntfy_username: string;
  topic_name: string;
  ntfy_topic: string;
  /** This user may publish to the topic on ntfy itself. */
  can_write: boolean;
  /** The topic's own direct-write setting. */
  direct_write: "off" | "users" | "everyone";
}

export interface Publisher {
  id: string;
  name: string;
  description: string;
  key_id: string;
  status: "active" | "disabled";
  all_topics: boolean;
  expires_at: string | null;
  sender: Sender | null;
  last_used_at: string | null;
  last_used_ip: string;
  created_at: string;
  topic_count: number;
  owner_user_id: string | null;
  owner_name: string | null;
  topic_access: "inherit" | "explicit";
}

export interface Permission {
  publisher_id: string;
  topic_id: string;
  sender: Sender | null;
  publisher_name: string;
  topic_name: string;
  ntfy_topic: string;
}

export interface Rule {
  id: string;
  name: string;
  type: string;
  config: Record<string, any>;
  topic_id: string | null;
  publisher_id: string | null;
  enabled: boolean;
  position: number;
  topic_name: string | null;
  publisher_name: string | null;
}

export interface AuditEntry {
  id: number;
  ts: string;
  actor_type: string;
  actor_name: string;
  action: string;
  target_type: string;
  target_name: string;
  result: "ok" | "pending" | "rejected" | "error";
  ip: string;
  detail: Record<string, any>;
}

export interface Finding {
  kind: string;
  severity: "info" | "warning" | "critical";
  subject: string;
  detail: string;
  repaired: boolean;
}

export interface ReconcileRun {
  id: number;
  started_at: string;
  finished_at: string | null;
  trigger: string;
  mode: string;
  ok: boolean;
  error: string;
  repaired: number;
  reported: number;
  findings: Finding[];
}

export interface UnmanagedUser {
  username: string;
  role: string;
  grants: { topic: string; permission: string }[];
}

export interface NtfySettings {
  base_url: string;
  public_url: string;
  admin_username: string;
  publisher_username: string;
  publisher_managed: boolean;
}

export interface NtfyAuth {
  username?: string;
  password?: string;
  token?: string;
}

export interface ConnInput {
  base_url: string;
  public_url: string;
  admin: NtfyAuth;
  publisher_mode: "auto" | "manual" | "keep";
  publisher: NtfyAuth;
}

export interface ConnReport {
  ok: boolean;
  admin_username: string;
  default_access: string;
  user_count: number;
  errors: string[];
  warnings: string[];
}

export interface General {
  reconcile_interval_minutes: number;
  reconcile_mode: "repair" | "report";
  audit_retention_days: number;
  audit_store_content: boolean;
  sender: Sender;
  publish_url: string;
}

export interface Meta {
  features: string[];
  sender_modes: { mode: string; default_template: string }[];
  key_prefix: string;
}

export interface Dashboard {
  counts: Record<string, number>;
  ntfy: { configured: boolean; reachable: boolean; base_url?: string; error?: string };
  last_reconcile: ReconcileRun | null;
  recent: AuditEntry[];
}

export interface SubscribeInfo {
  ntfy_url?: string;
}
