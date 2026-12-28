import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, get, type General, type Rendered, type Template, type TemplateVariable, type Topic } from "../api";
import { Badge, Card, Check, CopyButton, Field, Form, Loading, Modal, Page, useConfirmedDelete } from "../ui";

type Draft = Omit<Template, "id" | "topic_name" | "created_at">;

const blank: Draft = {
  name: "",
  description: "",
  topic_id: null,
  syntax: "simple",
  title: "",
  message: "",
  priority: "",
  tags: "",
  click: "",
  icon: "",
  attach: "",
  actions: "",
  markdown: false,
  variables: [],
  sample: {},
  enabled: true,
};

const starter: Draft = {
  ...blank,
  title: "{{service}} is {{status}}",
  message: "{{details}}",
  variables: [
    { name: "service", required: true, default: "", description: "" },
    { name: "status", required: true, default: "", description: "" },
    { name: "details", required: false, default: "No details given.", description: "" },
  ],
  sample: { service: "db-01", status: "down" },
};

export function Templates() {
  const q = useQuery({ queryKey: ["templates"], queryFn: () => get<Template[]>("/templates") });
  const [editing, setEditing] = useState<Template | "new" | null>(null);
  const confirmDelete = useConfirmedDelete();
  return (
    <Page
      title="Templates"
      intro="A template builds the notification from a few values, so a publisher only sends what changes. Use one by adding ?template=<name> to the publish address, or make it a topic's default."
      actions={
        <button className="btn primary" onClick={() => setEditing("new")}>
          New template
        </button>
      }
    >
      <Card flush>
        {!q.data ? (
          <Loading error={q.error} />
        ) : q.data.length === 0 ? (
          <div className="empty">No templates yet.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Available to</th>
                  <th>Syntax</th>
                  <th>Values</th>
                  <th>Status</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {q.data.map((t) => (
                  <tr key={t.id}>
                    <td>
                      <span className="mono">{t.name}</span>
                      {t.description && <div className="muted small">{t.description}</div>}
                    </td>
                    <td>{t.topic_id ? <Link to={`/topics/${t.topic_id}`}>{t.topic_name}</Link> : "Every topic"}</td>
                    <td>{t.syntax === "advanced" ? "Advanced" : "Simple"}</td>
                    <td className="muted small">
                      {t.variables.length === 0 ? "Any" : t.variables.map((v) => (v.required && !v.default ? v.name + "*" : v.name)).join(", ")}
                    </td>
                    <td>
                      <Badge value={t.enabled ? "active" : "disabled"} />
                    </td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" onClick={() => setEditing(t)}>
                        Edit
                      </button>
                      <button
                        className="btn small danger"
                        onClick={() => confirmDelete(`Delete the template ${t.name}? Publishers that use it by name will be sent on to ntfy unchanged or refused.`, `/templates/${t.id}`)}
                      >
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
      {editing && <EditTemplate template={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </Page>
  );
}

function EditTemplate({ template, onClose }: { template: Template | null; onClose: () => void }) {
  const topics = useQuery({ queryKey: ["topics"], queryFn: () => get<Topic[]>("/topics") });
  const general = useQuery({ queryKey: ["settings", "general"], queryFn: () => get<General>("/settings/general") });
  const [t, setT] = useState<Draft>(template ?? starter);
  const [sample, setSample] = useState(JSON.stringify((template ?? starter).sample, null, 2));
  const [preview, setPreview] = useState<{ rendered?: Rendered; error?: string }>({});
  const set = <K extends keyof Draft>(key: K, value: Draft[K]) => setT((old) => ({ ...old, [key]: value }));
  const setVariable = (i: number, change: Partial<TemplateVariable>) =>
    set(
      "variables",
      t.variables.map((v, n) => (n === i ? { ...v, ...change } : v)),
    );

  let input: Record<string, unknown> | null = null;
  try {
    const parsed = JSON.parse(sample || "{}");
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) input = parsed;
  } catch {
    input = null;
  }
  const body = { ...t, sample: input ?? {} };
  const key = JSON.stringify(body);

  // Render on the server shortly after the last change, so the preview is what publishers get.
  useEffect(() => {
    if (!input) {
      setPreview({ error: "The sample values are not a JSON object." });
      return;
    }
    const timer = setTimeout(() => {
      api<{ rendered?: Rendered; error?: string }>("POST", "/templates/preview", { template: body, input })
        .then(setPreview)
        .catch((e) => setPreview({ error: String(e?.message ?? e) }));
    }, 350);
    return () => clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  const topic = (topics.data ?? []).find((x) => x.id === t.topic_id);
  const address = `${general.data?.publish_url || "https://<publish-address>"}/${topic?.ntfy_name ?? "<topic>"}?template=${t.name || "<name>"}`;
  const curl = `curl -H "Authorization: Bearer <api key>" \\\n  -d '${JSON.stringify(input ?? {})}' \\\n  "${address}"`;
  const placeholder = t.syntax === "advanced" ? "{{.name}}" : "{{name}}";
  const r = preview.rendered;

  return (
    <Modal title={template ? `Edit template ${template.name}` : "New template"} onClose={onClose} wide>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          if (!input) throw new Error("The sample values are not a JSON object.");
          await api(template ? "PUT" : "POST", template ? `/templates/${template.id}` : "/templates", body);
          onClose();
        }}
      >
        <div className="grid-2">
          <Field label="Name" hint="What publishers put in ?template=. Lower-case letters, digits, - and _.">
            <input type="text" value={t.name} onChange={(e) => set("name", e.target.value.toLowerCase())} required pattern="[a-z0-9][a-z0-9_\-]{0,63}" autoFocus={!template} />
          </Field>
          <Field label="Available to" hint="A topic's own template wins over a shared one with the same name.">
            <select value={t.topic_id ?? ""} onChange={(e) => set("topic_id", e.target.value || null)}>
              <option value="">Every topic (shared)</option>
              {(topics.data ?? [])
                .filter((x) => x.status !== "deleting")
                .map((x) => (
                  <option key={x.id} value={x.id}>
                    Only {x.name}
                  </option>
                ))}
            </select>
          </Field>
        </div>
        <Field label="Description (optional)">
          <input type="text" value={t.description} onChange={(e) => set("description", e.target.value)} />
        </Field>
        <Field
          label="Syntax"
          hint={
            t.syntax === "advanced"
              ? 'Go template syntax, as ntfy uses: {{.name}}, {{if .failed}}…{{end}}, {{range .items}}…{{end}}, {{.name | upper}}. Good for webhooks whose JSON you cannot change.'
              : "Write {{name}} where a value goes; {{a.b}} reaches into nested JSON. No conditions or loops."
          }
        >
          <select value={t.syntax} onChange={(e) => set("syntax", e.target.value as Template["syntax"])}>
            <option value="simple">Simple placeholders</option>
            <option value="advanced">Advanced (conditions, loops, functions)</option>
          </select>
        </Field>

        <Field label="Title">
          <input type="text" value={t.title} onChange={(e) => set("title", e.target.value)} placeholder={`${placeholder} is down`} />
        </Field>
        <Field label="Message">
          <textarea rows={4} value={t.message} onChange={(e) => set("message", e.target.value)} />
        </Field>
        <div className="grid-2">
          <Field label="Priority (optional)" hint="1 to 5, or min, low, default, high, urgent. May contain placeholders.">
            <input type="text" value={t.priority} onChange={(e) => set("priority", e.target.value)} />
          </Field>
          <Field label="Tags (optional)" hint="Comma-separated; emoji short codes such as warning work.">
            <input type="text" value={t.tags} onChange={(e) => set("tags", e.target.value)} />
          </Field>
          <Field label="Click link (optional)">
            <input type="text" value={t.click} onChange={(e) => set("click", e.target.value)} />
          </Field>
          <Field label="Icon URL (optional)">
            <input type="text" value={t.icon} onChange={(e) => set("icon", e.target.value)} />
          </Field>
          <Field label="Attachment URL (optional)">
            <input type="text" value={t.attach} onChange={(e) => set("attach", e.target.value)} />
          </Field>
          <Field label="Action buttons (optional)" hint='ntfy format, e.g. view, Open, https://example.com/{{id}}'>
            <input type="text" value={t.actions} onChange={(e) => set("actions", e.target.value)} />
          </Field>
        </div>
        <div className="field">
          <Check checked={t.markdown} onChange={(v) => set("markdown", v)}>
            Format the message as Markdown
          </Check>
          <Check checked={t.enabled} onChange={(v) => set("enabled", v)}>
            Enabled
          </Check>
        </div>

        <div className="field">
          <div className="label">Values the publisher sends</div>
          <div className="hint" style={{ marginBottom: 8 }}>
            Optional. Listing a value lets you require it or give it a default; values you do not list can still be used. Publishers send them as a
            JSON body or as query parameters.
          </div>
          {t.variables.map((v, i) => (
            <div className="row" key={i} style={{ marginBottom: 6, flexWrap: "nowrap" }}>
              <input
                type="text"
                value={v.name}
                onChange={(e) => setVariable(i, { name: e.target.value })}
                placeholder="name"
                aria-label="Value name"
                style={{ flex: "1 1 0", minWidth: 0, width: "auto" }}
              />
              <input
                type="text"
                value={v.default}
                onChange={(e) => setVariable(i, { default: e.target.value })}
                placeholder="default (optional)"
                aria-label={`Default for ${v.name || "value"}`}
                style={{ flex: "2 1 0", minWidth: 0, width: "auto" }}
              />
              <Check checked={v.required} onChange={(c) => setVariable(i, { required: c })}>
                Required
              </Check>
              <button
                type="button"
                className="btn small"
                onClick={() =>
                  set(
                    "variables",
                    t.variables.filter((_, n) => n !== i),
                  )
                }
              >
                Remove
              </button>
            </div>
          ))}
          <div>
            <button type="button" className="btn small" onClick={() => set("variables", [...t.variables, { name: "", required: true, default: "", description: "" }])}>
              Add a value
            </button>
          </div>
        </div>

        <div className="grid-2">
          <Field label="Sample values" hint="A JSON object to try the template with. Saved with the template.">
            <textarea rows={8} className="mono" value={sample} onChange={(e) => setSample(e.target.value)} spellCheck={false} />
          </Field>
          <div className="field">
            <div className="label">Preview</div>
            {preview.error ? (
              <div className="notice bad">{preview.error}</div>
            ) : r ? (
              <dl className="kv">
                <dt>Title</dt>
                <dd>{r.title || <span className="muted">(none)</span>}</dd>
                <dt>Message</dt>
                <dd style={{ whiteSpace: "pre-wrap" }}>{r.message || <span className="muted">(none)</span>}</dd>
                {r.priority > 0 && (
                  <>
                    <dt>Priority</dt>
                    <dd>{r.priority}</dd>
                  </>
                )}
                {r.tags?.length > 0 && (
                  <>
                    <dt>Tags</dt>
                    <dd>{r.tags.join(", ")}</dd>
                  </>
                )}
                {[
                  ["Click", r.click],
                  ["Icon", r.icon],
                  ["Attachment", r.attach],
                  ["Actions", r.actions],
                ]
                  .filter(([, v]) => v)
                  .map(([label, v]) => (
                    <span key={label} style={{ display: "contents" }}>
                      <dt>{label}</dt>
                      <dd className="mono">{v}</dd>
                    </span>
                  ))}
              </dl>
            ) : (
              <div className="muted small">Rendering…</div>
            )}
          </div>
        </div>

        <div className="field">
          <div className="row" style={{ justifyContent: "space-between" }}>
            <div className="label">How a publisher uses it</div>
            <CopyButton text={curl} label="Copy example" />
          </div>
          <pre>{curl}</pre>
        </div>
      </Form>
    </Modal>
  );
}
