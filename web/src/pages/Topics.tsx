import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, get, type General, type Grant, type Meta, type Permission, type Publisher, type Sender, type SubscribeInfo, type Template, type Topic, type User } from "../api";
import { Badge, Card, Check, CopyButton, Field, Form, Loading, Modal, Page, SenderEditor, describeSender, useAction, useConfirmedDelete, useToast, when } from "../ui";

export const useMeta = () => useQuery({ queryKey: ["meta"], queryFn: () => get<Meta>("/meta"), staleTime: Infinity });

export function Topics() {
  const navigate = useNavigate();
  const q = useQuery({ queryKey: ["topics"], queryFn: () => get<Topic[]>("/topics") });
  const [creating, setCreating] = useState(false);
  return (
    <Page
      title="Topics"
      intro="ntfy has no step for creating a topic, so the manager keeps the list. Each topic gets a long random name that cannot be guessed."
      actions={
        <button className="btn primary" onClick={() => setCreating(true)}>
          New topic
        </button>
      }
    >
      <Card flush>
        {!q.data ? (
          <Loading error={q.error} />
        ) : q.data.length === 0 ? (
          <div className="empty">No topics yet.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>ntfy topic name</th>
                  <th>Status</th>
                  <th className="num">Subscribers</th>
                  <th className="num">Publishers</th>
                  <th>Owner</th>
                </tr>
              </thead>
              <tbody>
                {q.data.map((t) => (
                  <tr key={t.id} className="clickable" onClick={() => navigate(`/topics/${t.id}`)}>
                    <td>
                      <Link to={`/topics/${t.id}`} onClick={(e) => e.stopPropagation()}>
                        {t.name}
                      </Link>
                    </td>
                    <td className="mono">{t.ntfy_name}</td>
                    <td>
                      <div className="row">
                        <Badge value={t.status} />
                        {t.origin === "imported" && <Badge value="imported" kind="info" />}
                      </div>
                    </td>
                    <td className="num">{t.subscribers}</td>
                    <td className="num">{t.publishers}</td>
                    <td>{t.owner}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {creating && <CreateTopic onClose={() => setCreating(false)} onCreated={(t) => navigate(`/topics/${t.id}`)} />}
    </Page>
  );
}

function CreateTopic({ onClose, onCreated }: { onClose: () => void; onCreated: (t: Topic) => void }) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [existing, setExisting] = useState(false);
  const [ntfyName, setNtfyName] = useState("");
  return (
    <Modal title="New topic" onClose={onClose}>
      <Form
        submit="Create topic"
        onCancel={onClose}
        onSubmit={async () => onCreated(await api<Topic>("POST", "/topics", { name, description, ntfy_name: existing ? ntfyName : "" }))}
      >
        <Field label="Name" hint="Shown here and, by default, used as the notification title.">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} autoFocus required />
        </Field>
        <Field label="Description (optional)">
          <input type="text" value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <div className="field">
          <Check checked={existing} onChange={setExisting}>
            Use an existing ntfy topic name
            <div className="hint">For a topic already in use, so current subscribers keep working. A known or short name is easier to guess.</div>
          </Check>
        </div>
        {existing && (
          <Field label="ntfy topic name">
            <input type="text" value={ntfyName} onChange={(e) => setNtfyName(e.target.value)} pattern="[-_A-Za-z0-9]{1,64}" required />
          </Field>
        )}
      </Form>
    </Modal>
  );
}

export function TopicDetail() {
  const { id } = useParams();
  const navigate = useNavigate();
  const toast = useToast();
  const q = useQuery({
    queryKey: ["topics", id],
    queryFn: () => get<{ topic: Topic; grants: Grant[]; permissions: Permission[]; subscribe: SubscribeInfo }>(`/topics/${id}`),
    refetchInterval: (query) => (query.state.data && !query.state.data.topic.public_read_synced ? 5000 : false),
  });
  const users = useQuery({ queryKey: ["users"], queryFn: () => get<User[]>("/users") });
  const publishers = useQuery({ queryKey: ["publishers"], queryFn: () => get<Publisher[]>("/publishers") });
  const general = useQuery({ queryKey: ["settings", "general"], queryFn: () => get<General>("/settings/general") });
  const templateList = useQuery({ queryKey: ["templates"], queryFn: () => get<Template[]>("/templates") });
  const [editing, setEditing] = useState(false);
  const [userID, setUserID] = useState("");
  const [publisherID, setPublisherID] = useState("");
  const [override, setOverride] = useState<Permission | null>(null);
  const confirmDelete = useConfirmedDelete();

  const grant = useAction((user: string) => api("PUT", "/grants", { user_id: user, topic_id: id }), { success: "Access granted", onSuccess: () => setUserID("") });
  const allow = useAction((publisher: string) => api("PUT", "/permissions", { publisher_id: publisher, topic_id: id }), {
    success: "Publisher allowed",
    onSuccess: () => setPublisherID(""),
  });
  const setStatus = useAction((status: string) => api("PATCH", `/topics/${id}`, { status }));
  const test = useAction(() => api("POST", `/topics/${id}/test`, {}), { success: "Test message sent" });
  const setPublic = useAction((change: { public_read?: boolean; public_write?: boolean; direct_write?: string }) => api("PATCH", `/topics/${id}`, change), {
    success: "Access updated",
  });
  const grantWrite = useAction((g: Grant) => api("PATCH", `/grants/${g.user_id}/${g.topic_id}`, { can_write: !g.can_write }), { success: "Access updated" });

  if (!q.data) return <Loading error={q.error} />;
  const { topic, grants, permissions } = q.data;
  const subscribed = new Set(grants.map((g) => g.user_id));
  const allowed = new Set(permissions.map((p) => p.publisher_id));
  const everywhere = (publishers.data ?? []).filter((p) => p.all_topics && !allowed.has(p.id));
  const publishURL = (general.data?.publish_url || "https://<publish-address>") + "/" + topic.ntfy_name;
  const curl = topic.public_write
    ? `curl -H "Title: Hello" \\\n  -d "Message text" \\\n  ${publishURL}`
    : `curl -H "Authorization: Bearer <api key>" \\\n  -H "Title: Hello" \\\n  -d "Message text" \\\n  ${publishURL}`;
  const locked = topic.status === "deleting" || setPublic.isPending;
  const changeDirectWrite = (mode: string) => {
    const questions: Record<string, string> = {
      off: `Stop direct publishing to ${topic.name}? Only users you allow one by one can still publish on ntfy itself.`,
      users: `Let every user with access to ${topic.name} publish on ntfy itself? Those messages skip the manager: no rules, no sender label, no audit log entry.`,
      everyone: `Let anyone publish to ${topic.name} on ntfy itself, with or without a login? Those messages skip the manager: no rules, no sender label, no audit log entry.`,
    };
    if (window.confirm(questions[mode])) setPublic.mutate({ direct_write: mode });
  };
  const toggleGrantWrite = (g: Grant) => {
    const question = g.can_write
      ? `Stop ${g.user_name} from publishing to ${topic.name} on ntfy itself?`
      : `Let ${g.user_name} publish to ${topic.name} on ntfy itself? Those messages skip the manager: no rules, no sender label, no audit log entry.`;
    if (window.confirm(question)) grantWrite.mutate(g);
  };
  const togglePublicRead = () => {
    const question = topic.public_read
      ? `Stop public reading of ${topic.name}? People without a login can no longer connect, but ntfy keeps anonymous subscriptions that are already open until they reconnect or ntfy restarts. Users with a grant are not affected.`
      : `Let anyone read ${topic.name}? Everyone who knows the topic name can subscribe on ntfy without a login.`;
    if (window.confirm(question)) setPublic.mutate({ public_read: !topic.public_read });
  };
  const togglePublicWrite = () => {
    const question = topic.public_write
      ? `Stop public publishing to ${topic.name}? Only publishers with an API key can send again.`
      : `Let anyone publish to ${topic.name}? Everyone who knows the topic name can send messages through the manager without an API key. Rules still apply.`;
    if (window.confirm(question)) setPublic.mutate({ public_write: !topic.public_write });
  };

  return (
    <Page
      title={topic.name}
      intro={
        <>
          <Link to="/topics">Topics</Link> › {topic.description || <span className="mono">{topic.ntfy_name}</span>}
        </>
      }
      actions={
        <>
          <button className="btn" disabled={test.isPending || topic.status === "deleting"} onClick={() => test.mutate()}>
            Send test message
          </button>
          <button className="btn" onClick={() => setEditing(true)} disabled={topic.status === "deleting"}>
            Edit
          </button>
          {topic.status !== "deleting" && (
            <button className="btn" onClick={() => setStatus.mutate(topic.status === "active" ? "disabled" : "active")}>
              {topic.status === "active" ? "Disable publishing" : "Enable publishing"}
            </button>
          )}
          <button
            className="btn danger"
            onClick={() =>
              confirmDelete(
                `Delete ${topic.name}? All ${grants.length} subscriber grant(s) are revoked, open subscriptions end, and publishers can no longer post to it.`,
                `/topics/${topic.id}`,
                () => navigate("/topics"),
              )
            }
          >
            Delete
          </button>
        </>
      }
    >
      {topic.status === "deleting" && <div className="notice warn">This topic is being deleted. Its remaining grants are still being revoked in ntfy; this is retried automatically.</div>}

      <div className="grid-2">
        <Card title="Details">
          <dl className="kv">
            <dt>ntfy topic name</dt>
            <dd className="row">
              <span className="mono">{topic.ntfy_name}</span>
              <CopyButton text={topic.ntfy_name} />
            </dd>
            <dt>Subscribe URL</dt>
            <dd className="mono">{(q.data.subscribe.ntfy_url ?? "") + "/" + topic.ntfy_name}</dd>
            <dt>Status</dt>
            <dd className="row">
              <Badge value={topic.status} />
              {topic.origin === "imported" && <Badge value="imported" kind="info" />}
            </dd>
            <dt>Owner</dt>
            <dd>{topic.owner || "—"}</dd>
            <dt>Sender shown as</dt>
            <dd>{describeSender(topic.sender, `Global default (${describeSender(general.data?.sender)})`)}</dd>
            <dt>Title when none is sent</dt>
            <dd>{topic.default_title ? `"${topic.name}"` : "ntfy's default (the topic name above)"}</dd>
            <dt>Template</dt>
            <dd>
              {topic.default_template_id ? (
                <>
                  <span className="mono">{templateList.data?.find((t) => t.id === topic.default_template_id)?.name ?? "…"}</span> by default
                </>
              ) : (
                "No default"
              )}
              {topic.require_template && "; plain messages are refused"}
              {" · "}
              <Link to="/templates">Templates</Link>
            </dd>
            <dt>Created</dt>
            <dd>{when(topic.created_at)}</dd>
          </dl>
        </Card>
        <Card title="Publishing to this topic" actions={<CopyButton text={curl} label="Copy example" />}>
          <p className="muted small">
            Publishers post to the manager, never to ntfy. The request format is the same as ntfy's
            {topic.public_write ? "; this topic also accepts messages without an API key." : ", with the publisher's API key as the Bearer token."}
          </p>
          <pre>{curl}</pre>
          {!general.data?.publish_url && (
            <p className="muted small" style={{ marginTop: 8 }}>
              Set the public publish URL under <Link to="/settings">Settings</Link> to fill in the address.
            </p>
          )}
        </Card>
      </div>

      <Card title="Public and direct access">
        {!topic.public_read_synced && (
          <div className="notice warn" style={{ marginBottom: 14 }}>
            ntfy has not confirmed the latest change yet; it is retried automatically.
            {topic.public_read_error && <> Last error: {topic.public_read_error}</>}
          </div>
        )}
        <dl className="kv">
          <dt>Public read</dt>
          <dd className="row">
            <Badge value={topic.public_read ? "on" : "off"} kind={topic.public_read ? "warn" : undefined} />
            <span className="muted small">
              {topic.public_read
                ? "Anyone who knows the topic name can subscribe on ntfy without a login."
                : "Only users with read access can subscribe."}
            </span>
            <button className="btn small" disabled={locked} onClick={togglePublicRead}>
              {topic.public_read ? "Disable public read" : "Enable public read"}
            </button>
          </dd>
          <dt>Public write</dt>
          <dd className="row">
            <Badge value={topic.public_write ? "on" : "off"} kind={topic.public_write ? "warn" : undefined} />
            <span className="muted small">
              {topic.public_write
                ? "Anyone who knows the topic name can publish through the manager without an API key. Rules and the audit log still apply."
                : "Only publishers with an API key can send."}
            </span>
            <button className="btn small" disabled={locked} onClick={togglePublicWrite}>
              {topic.public_write ? "Disable public write" : "Enable public write"}
            </button>
          </dd>
          <dt>Direct write to ntfy</dt>
          <dd className="row">
            <Badge value={topic.direct_write === "off" ? "off" : topic.direct_write} kind={topic.direct_write === "off" ? undefined : "warn"} />
            <select
              value={topic.direct_write}
              disabled={locked}
              onChange={(e) => changeDirectWrite(e.target.value)}
              style={{ maxWidth: 320 }}
              aria-label="Who may publish on ntfy itself"
            >
              <option value="off">Only users allowed one by one</option>
              <option value="users">Every user with access to this topic</option>
              <option value="everyone">Anyone, with or without a login</option>
            </select>
            <span className="muted small">
              Publishing on ntfy itself skips the manager: no rules, no sender label and no audit log entry. Allow a single user under Subscribers
              below.
            </span>
          </dd>
        </dl>
      </Card>

      <Card title={`Subscribers (${grants.length})`} flush>
        {grants.length === 0 ? (
          <div className="empty">Nobody can read this topic yet.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>User</th>
                  <th>ntfy username</th>
                  <th>Status</th>
                  <th>Direct write to ntfy</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {grants.map((g) => (
                  <tr key={g.user_id}>
                    <td>
                      <Link to={`/users/${g.user_id}`}>{g.user_name}</Link>
                    </td>
                    <td className="mono">{g.ntfy_username}</td>
                    <td>
                      <Badge value={g.status} />
                      {g.status !== "active" && g.last_error && <div className="muted small">{g.last_error}</div>}
                    </td>
                    <td>
                      {topic.direct_write !== "off" ? (
                        <span className="muted small">Yes, by the topic's setting</span>
                      ) : (
                        <span className="row">
                          <Badge value={g.can_write ? "allowed" : "no"} kind={g.can_write ? "warn" : undefined} />
                          <button className="btn small" disabled={g.status === "pending_revoke" || grantWrite.isPending} onClick={() => toggleGrantWrite(g)}>
                            {g.can_write ? "Stop direct write" : "Allow direct write"}
                          </button>
                        </span>
                      )}
                    </td>
                    <td className="actions">
                      <button
                        className="btn small danger"
                        onClick={() => confirmDelete(`Revoke ${g.user_name}'s access? An open subscription ends immediately.`, `/grants/${g.user_id}/${topic.id}`)}
                      >
                        Revoke
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {topic.status !== "deleting" && (
          <div className="card-body row" style={{ borderTop: "1px solid var(--border)" }}>
            <select value={userID} onChange={(e) => setUserID(e.target.value)} style={{ maxWidth: 320 }} aria-label="User to grant">
              <option value="">Choose a user…</option>
              {(users.data ?? [])
                .filter((u) => !subscribed.has(u.id) && u.status !== "pending_delete")
                .map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.name} ({u.ntfy_username})
                  </option>
                ))}
            </select>
            <button className="btn primary" disabled={!userID || grant.isPending} onClick={() => grant.mutate(userID)}>
              Grant read access
            </button>
          </div>
        )}
      </Card>

      <Card title={`Publishers (${permissions.length + everywhere.length})`} flush>
        {permissions.length + everywhere.length === 0 ? (
          <div className="empty">No publisher may post to this topic yet.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Publisher</th>
                  <th>Sender shown as</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {permissions.map((p) => (
                  <tr key={p.publisher_id}>
                    <td>
                      <Link to={`/publishers/${p.publisher_id}`}>{p.publisher_name}</Link>
                    </td>
                    <td>{describeSender(p.sender, "Inherited")}</td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" onClick={() => setOverride(p)}>
                        Sender override
                      </button>
                      <button
                        className="btn small danger"
                        onClick={() => confirmDelete(`Stop ${p.publisher_name} from publishing to ${topic.name}?`, `/permissions/${p.publisher_id}/${topic.id}`)}
                      >
                        Remove
                      </button>
                    </td>
                  </tr>
                ))}
                {everywhere.map((p) => (
                  <tr key={p.id}>
                    <td>
                      <Link to={`/publishers/${p.id}`}>{p.name}</Link>
                    </td>
                    <td className="muted">May publish to every topic</td>
                    <td />
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {topic.status !== "deleting" && (
          <div className="card-body row" style={{ borderTop: "1px solid var(--border)" }}>
            <select value={publisherID} onChange={(e) => setPublisherID(e.target.value)} style={{ maxWidth: 320 }} aria-label="Publisher to allow">
              <option value="">Choose a publisher…</option>
              {(publishers.data ?? [])
                .filter((p) => !allowed.has(p.id))
                .map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
            </select>
            <button className="btn primary" disabled={!publisherID || allow.isPending} onClick={() => allow.mutate(publisherID)}>
              Allow publishing
            </button>
          </div>
        )}
      </Card>

      {editing && <EditTopic topic={topic} onClose={() => setEditing(false)} />}
      {override && (
        <SenderOverride
          permission={override}
          onClose={() => setOverride(null)}
          onSaved={() => {
            setOverride(null);
            toast("Sender override saved");
          }}
        />
      )}
    </Page>
  );
}

function EditTopic({ topic, onClose }: { topic: Topic; onClose: () => void }) {
  const meta = useMeta();
  const [name, setName] = useState(topic.name);
  const [description, setDescription] = useState(topic.description);
  const [owner, setOwner] = useState(topic.owner);
  const [defaultTitle, setDefaultTitle] = useState(topic.default_title);
  const [sender, setSender] = useState<Sender | null>(topic.sender);
  const templates = useQuery({ queryKey: ["templates"], queryFn: () => get<Template[]>("/templates") });
  const [templateID, setTemplateID] = useState(topic.default_template_id ?? "");
  const [requireTemplate, setRequireTemplate] = useState(topic.require_template);
  return (
    <Modal title="Edit topic" onClose={onClose} wide>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          await api("PATCH", `/topics/${topic.id}`, {
            name,
            description,
            owner,
            default_title: defaultTitle,
            sender,
            default_template_id: templateID || null,
            require_template: requireTemplate,
          });
          onClose();
        }}
      >
        <Field label="Name">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} required />
        </Field>
        <Field label="Description">
          <input type="text" value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <Field label="Owner">
          <input type="text" value={owner} onChange={(e) => setOwner(e.target.value)} />
        </Field>
        <div className="field">
          <Check checked={defaultTitle} onChange={setDefaultTitle}>
            Use the topic name as the title when a message has none
            <div className="hint">Otherwise the ntfy app shows the long random topic name.</div>
          </Check>
        </div>
        <Field
          label="Default template"
          hint="Used when a publisher names no template, so they only send the values. A publisher can still pick another with ?template=<name>, or send a plain message with ?template=no."
        >
          <select value={templateID} onChange={(e) => setTemplateID(e.target.value)}>
            <option value="">None</option>
            {(templates.data ?? [])
              .filter((t) => !t.topic_id || t.topic_id === topic.id)
              .map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                  {t.topic_id ? " (this topic)" : " (shared)"}
                  {t.enabled ? "" : " (disabled)"}
                </option>
              ))}
          </select>
        </Field>
        <div className="field">
          <Check checked={requireTemplate} onChange={setRequireTemplate}>
            Only accept messages sent with a template
            <div className="hint">Plain messages, and templates this manager does not know, are refused on this topic.</div>
          </Check>
        </div>
        <SenderEditor value={sender} onChange={setSender} meta={meta.data} allowInherit inheritLabel="Use the global default" />
        <p className="muted small">The ntfy topic name cannot be changed; subscribers would silently stop receiving messages.</p>
      </Form>
    </Modal>
  );
}

/** Edits the sender setting for one publisher on one topic, the most specific level. */
export function SenderOverride({ permission, onClose, onSaved }: { permission: Permission; onClose: () => void; onSaved: () => void }) {
  const meta = useMeta();
  const [sender, setSender] = useState<Sender | null>(permission.sender);
  return (
    <Modal title={`${permission.publisher_name} → ${permission.topic_name}`} onClose={onClose} wide>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          await api("PUT", "/permissions", { publisher_id: permission.publisher_id, topic_id: permission.topic_id, sender });
          onSaved();
        }}
      >
        <p className="muted">This setting applies only when this publisher posts to this topic. It wins over the publisher's and the topic's own setting.</p>
        <SenderEditor value={sender} onChange={setSender} meta={meta.data} allowInherit inheritLabel="No override (use the publisher or topic setting)" />
      </Form>
    </Modal>
  );
}
