import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, get, type Publisher, type Rule, type Topic } from "../api";
import { Badge, Card, Check, Field, Form, Loading, Modal, Page, useAction, useConfirmedDelete } from "../ui";
import { useMeta } from "./Topics";

type Config = Record<string, any>;

const types: Record<string, { label: string; help: string; initial: Config }> = {
  rate_limit: {
    label: "Rate limit / quota",
    help: "Caps how many messages are delivered in a time window. Use a long window for a daily quota.",
    initial: { limit: 60, window_seconds: 3600, scope: "publisher" },
  },
  max_priority: {
    label: "Maximum priority",
    help: "Stops publishers from sending urgent notifications where they should not.",
    initial: { max: 3, mode: "clamp" },
  },
  size_limit: {
    label: "Size limits",
    help: "Limits the message, title and attachment size. Zero means no limit for that part.",
    initial: { max_message_bytes: 0, max_title_bytes: 0, max_attachment_bytes: 0 },
  },
  features: {
    label: "Allowed features",
    help: "Switches off ntfy features such as attachments, actions or e-mail forwarding.",
    initial: { deny: [], mode: "reject" },
  },
  time_window: {
    label: "Time window",
    help: "Allows or blocks publishing during certain hours and days.",
    initial: { timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", days: [], start: "08:00", end: "18:00", mode: "allow" },
  },
  content_filter: {
    label: "Content filter",
    help: "Checks the title, message or tags against regular expressions.",
    initial: { patterns: [], fields: ["title", "message"], mode: "deny", case_insensitive: true },
  },
  ip_allowlist: {
    label: "IP allowlist",
    help: "Only accepts requests from the listed addresses or ranges.",
    initial: { cidrs: [] },
  },
  dedupe: {
    label: "Duplicate suppression",
    help: "Refuses a message identical to one the same publisher just sent to the same topic.",
    initial: { window_seconds: 60 },
  },
};

const dayNames = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function duration(seconds: number): string {
  if (seconds % 86400 === 0) return `${seconds / 86400} day(s)`;
  if (seconds % 3600 === 0) return `${seconds / 3600} hour(s)`;
  if (seconds % 60 === 0) return `${seconds / 60} minute(s)`;
  return `${seconds} second(s)`;
}

function summary(r: Rule): string {
  const c = r.config;
  switch (r.type) {
    case "rate_limit":
      return `${c.limit} per ${duration(c.window_seconds)}, counted per ${String(c.scope).replace("_", " and ")}`;
    case "max_priority":
      return `Priority above ${c.max} is ${c.mode === "clamp" ? "lowered" : "rejected"}`;
    case "size_limit":
      return (
        [c.max_message_bytes && `message ≤ ${c.max_message_bytes} B`, c.max_title_bytes && `title ≤ ${c.max_title_bytes} B`, c.max_attachment_bytes && `attachment ≤ ${c.max_attachment_bytes} B`]
          .filter(Boolean)
          .join(", ") || "No limits set"
      );
    case "features":
      return `${c.mode === "strip" ? "Removes" : "Rejects"}: ${(c.deny as string[]).map((f) => f.replace(/_/g, " ")).join(", ")}`;
    case "time_window":
      return `${c.mode === "allow" ? "Only" : "Never"} ${c.start}–${c.end} ${c.timezone}${c.days?.length ? " on " + (c.days as number[]).map((d) => dayNames[d]).join(", ") : ""}`;
    case "content_filter":
      return `${c.mode === "deny" ? "Rejects if" : "Requires that"} ${(c.fields as string[]).join("/")} matches ${(c.patterns as string[]).length} pattern(s)`;
    case "ip_allowlist":
      return (c.cidrs as string[]).join(", ");
    case "dedupe":
      return `Within ${duration(c.window_seconds)}`;
  }
  return "";
}

function scope(r: Rule): string {
  if (r.topic_name && r.publisher_name) return `${r.publisher_name} → ${r.topic_name}`;
  if (r.topic_name) return `Topic: ${r.topic_name}`;
  if (r.publisher_name) return `Publisher: ${r.publisher_name}`;
  return "Everything";
}

export function Rules() {
  const q = useQuery({ queryKey: ["rules"], queryFn: () => get<Rule[]>("/rules") });
  const [editing, setEditing] = useState<Rule | "new" | null>(null);
  const toggle = useAction((r: Rule) => api("PATCH", `/rules/${r.id}`, { enabled: !r.enabled }));
  const confirmDelete = useConfirmedDelete();
  return (
    <Page
      title="Rules"
      intro="Checks every message must pass after the publisher's permission is confirmed. Rules run in order; the first one that rejects ends the request, and every decision is written to the audit log."
      actions={
        <button className="btn primary" onClick={() => setEditing("new")}>
          New rule
        </button>
      }
    >
      <Card flush>
        {!q.data ? (
          <Loading error={q.error} />
        ) : q.data.length === 0 ? (
          <div className="empty">No rules. A publisher with permission can currently send anything ntfy accepts.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th className="num">Order</th>
                  <th>Rule</th>
                  <th>Applies to</th>
                  <th>What it does</th>
                  <th>Status</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {q.data.map((r) => (
                  <tr key={r.id}>
                    <td className="num">{r.position}</td>
                    <td>
                      {r.name}
                      <div className="muted small">{types[r.type]?.label ?? r.type}</div>
                    </td>
                    <td>{scope(r)}</td>
                    <td>{summary(r)}</td>
                    <td>
                      <Badge value={r.enabled ? "active" : "disabled"} />
                    </td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" onClick={() => toggle.mutate(r)}>
                        {r.enabled ? "Disable" : "Enable"}
                      </button>
                      <button className="btn small" onClick={() => setEditing(r)}>
                        Edit
                      </button>
                      <button className="btn small danger" onClick={() => confirmDelete(`Delete the rule "${r.name}"?`, `/rules/${r.id}`)}>
                        Delete
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {editing && <RuleEditor rule={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </Page>
  );
}

function lines(v: string): string[] {
  return v
    .split("\n")
    .map((s) => s.trim())
    .filter(Boolean);
}

function RuleEditor({ rule, onClose }: { rule: Rule | null; onClose: () => void }) {
  const meta = useMeta();
  const topics = useQuery({ queryKey: ["topics"], queryFn: () => get<Topic[]>("/topics") });
  const publishers = useQuery({ queryKey: ["publishers"], queryFn: () => get<Publisher[]>("/publishers") });
  const [type, setType] = useState(rule?.type ?? "rate_limit");
  const [name, setName] = useState(rule?.name ?? "");
  const [config, setConfig] = useState<Config>(rule?.config ?? types.rate_limit.initial);
  const [topicID, setTopicID] = useState(rule?.topic_id ?? "");
  const [publisherID, setPublisherID] = useState(rule?.publisher_id ?? "");
  const [position, setPosition] = useState(rule?.position ?? 100);
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  // Multi-line inputs keep their raw text so typing a new line is not swallowed.
  const [patterns, setPatterns] = useState(((rule?.config.patterns as string[]) ?? []).join("\n"));
  const [cidrs, setCidrs] = useState(((rule?.config.cidrs as string[]) ?? []).join("\n"));

  const set = (patch: Config) => setConfig((c) => ({ ...c, ...patch }));
  const num = (key: string, min = 0) => (
    <input type="number" min={min} value={config[key] ?? 0} onChange={(e) => set({ [key]: Number(e.target.value) })} required />
  );
  const toggleIn = (key: string, value: string | number) => {
    const list: (string | number)[] = config[key] ?? [];
    set({ [key]: list.includes(value) ? list.filter((x) => x !== value) : [...list, value] });
  };

  return (
    <Modal title={rule ? "Edit rule" : "New rule"} onClose={onClose} wide>
      <Form
        submit={rule ? "Save rule" : "Create rule"}
        onCancel={onClose}
        onSubmit={async () => {
          const cfg = { ...config };
          if (type === "content_filter") cfg.patterns = lines(patterns);
          if (type === "ip_allowlist") cfg.cidrs = lines(cidrs);
          const body = { name, type, config: cfg, topic_id: topicID || null, publisher_id: publisherID || null, position, enabled };
          await (rule ? api("PATCH", `/rules/${rule.id}`, body) : api("POST", "/rules", body));
          onClose();
        }}
      >
        <Field label="Type" hint={types[type]?.help}>
          <select
            value={type}
            disabled={!!rule}
            onChange={(e) => {
              setType(e.target.value);
              setConfig(types[e.target.value].initial);
            }}
          >
            {Object.entries(types).map(([key, t]) => (
              <option key={key} value={key}>
                {t.label}
              </option>
            ))}
          </select>
        </Field>
        <Field label="Name" hint="Shown to the publisher when this rule rejects a message.">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} required autoFocus={!rule} />
        </Field>

        {type === "rate_limit" && (
          <div className="inline-fields">
            <Field label="Messages allowed">{num("limit")}</Field>
            <Field label="Window (seconds)" hint="3600 = hour, 86400 = day">
              {num("window_seconds", 1)}
            </Field>
            <Field label="Counted per">
              <select value={config.scope} onChange={(e) => set({ scope: e.target.value })}>
                <option value="publisher">Publisher (all its topics together)</option>
                <option value="publisher_topic">Publisher and topic</option>
                <option value="topic">Topic (all publishers together)</option>
              </select>
            </Field>
          </div>
        )}

        {type === "max_priority" && (
          <div className="inline-fields">
            <Field label="Highest priority allowed">
              <select value={config.max} onChange={(e) => set({ max: Number(e.target.value) })}>
                <option value={1}>1 – min</option>
                <option value={2}>2 – low</option>
                <option value={3}>3 – default</option>
                <option value={4}>4 – high</option>
                <option value={5}>5 – urgent</option>
              </select>
            </Field>
            <Field label="When a message is above it">
              <select value={config.mode} onChange={(e) => set({ mode: e.target.value })}>
                <option value="clamp">Lower it and deliver</option>
                <option value="reject">Reject the message</option>
              </select>
            </Field>
          </div>
        )}

        {type === "size_limit" && (
          <div className="inline-fields">
            <Field label="Message (bytes)">{num("max_message_bytes")}</Field>
            <Field label="Title (bytes)">{num("max_title_bytes")}</Field>
            <Field label="Attachment (bytes)">{num("max_attachment_bytes")}</Field>
          </div>
        )}

        {type === "features" && (
          <>
            <div className="field">
              <span className="label">Features to deny</span>
              <div className="chips">
                {(meta.data?.features ?? []).map((f) => (
                  <Check key={f} checked={(config.deny ?? []).includes(f)} onChange={() => toggleIn("deny", f)}>
                    {f.replace(/_/g, " ")}
                  </Check>
                ))}
              </div>
            </div>
            <Field label="When a message uses one" hint="Uploads, templates, UnifiedPush and sequence IDs cannot be removed, so those messages are always rejected.">
              <select value={config.mode} onChange={(e) => set({ mode: e.target.value })}>
                <option value="reject">Reject the message</option>
                <option value="strip">Remove the feature and deliver</option>
              </select>
            </Field>
          </>
        )}

        {type === "time_window" && (
          <>
            <div className="inline-fields">
              <Field label="From">
                <input type="time" value={config.start} onChange={(e) => set({ start: e.target.value })} required />
              </Field>
              <Field label="Until" hint="Earlier than From means overnight.">
                <input type="time" value={config.end} onChange={(e) => set({ end: e.target.value })} required />
              </Field>
              <Field label="Timezone" hint="IANA name, e.g. Europe/Berlin">
                <input type="text" value={config.timezone} onChange={(e) => set({ timezone: e.target.value.trim() })} required />
              </Field>
            </div>
            <div className="field">
              <span className="label">Days</span>
              <div className="chips">
                {dayNames.map((d, i) => (
                  <Check key={d} checked={(config.days ?? []).includes(i)} onChange={() => toggleIn("days", i)}>
                    {d}
                  </Check>
                ))}
              </div>
              <div className="hint">Leave all unticked for every day.</div>
            </div>
            <Field label="Inside this window">
              <select value={config.mode} onChange={(e) => set({ mode: e.target.value })}>
                <option value="allow">Publishing is allowed (and refused outside it)</option>
                <option value="deny">Publishing is refused (and allowed outside it)</option>
              </select>
            </Field>
          </>
        )}

        {type === "content_filter" && (
          <>
            <Field label="Patterns" hint="One regular expression per line (RE2 syntax).">
              <textarea value={patterns} onChange={(e) => setPatterns(e.target.value)} placeholder={"password\\s*[:=]\n\\bsecret\\b"} required />
            </Field>
            <div className="field">
              <span className="label">Check</span>
              <div className="chips">
                {["title", "message", "tags"].map((f) => (
                  <Check key={f} checked={(config.fields ?? []).includes(f)} onChange={() => toggleIn("fields", f)}>
                    {f}
                  </Check>
                ))}
                <Check checked={!!config.case_insensitive} onChange={(v) => set({ case_insensitive: v })}>
                  ignore upper/lower case
                </Check>
              </div>
            </div>
            <Field label="Behaviour">
              <select value={config.mode} onChange={(e) => set({ mode: e.target.value })}>
                <option value="deny">Reject messages that match any pattern</option>
                <option value="require">Reject messages that match no pattern</option>
              </select>
            </Field>
          </>
        )}

        {type === "ip_allowlist" && (
          <Field label="Allowed addresses" hint="One IP address or CIDR range per line. Behind a proxy, TRUST_PROXY must be on for the real address to be seen.">
            <textarea value={cidrs} onChange={(e) => setCidrs(e.target.value)} placeholder={"203.0.113.10\n10.0.0.0/8"} required />
          </Field>
        )}

        {type === "dedupe" && (
          <Field label="Window (seconds)" hint="Kept in memory, so the window starts over when the manager restarts. Updates with a sequence ID are never treated as duplicates.">
            {num("window_seconds", 1)}
          </Field>
        )}

        <div className="inline-fields">
          <Field label="Topic">
            <select value={topicID} onChange={(e) => setTopicID(e.target.value)}>
              <option value="">Every topic</option>
              {(topics.data ?? []).map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Publisher">
            <select value={publisherID} onChange={(e) => setPublisherID(e.target.value)}>
              <option value="">Every publisher</option>
              {(publishers.data ?? []).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Order" hint="Lower runs first.">
            <input type="number" value={position} onChange={(e) => setPosition(Number(e.target.value))} required />
          </Field>
        </div>
        <div className="field">
          <Check checked={enabled} onChange={setEnabled}>
            Enabled
          </Check>
        </div>
      </Form>
    </Modal>
  );
}
