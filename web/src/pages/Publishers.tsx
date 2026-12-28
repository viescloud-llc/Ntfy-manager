import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, get, type Grant, type Permission, type Publisher, type Sender, type Topic, type User } from "../api";
import { Badge, Card, Check, Field, Form, Loading, Modal, Page, Secret, SenderEditor, ago, describeSender, isoToLocal, localToISO, useAction, useConfirmedDelete, useToast, when } from "../ui";
import { SenderOverride, useMeta } from "./Topics";

const follows = (p: Publisher) => p.topic_access === "inherit" && !!p.owner_user_id;

/** Owner and topic-access fields shared by the create and edit forms. */
function OwnerFields({
  owner,
  setOwner,
  access,
  setAccess,
  fixed,
}: {
  owner: string;
  setOwner: (v: string) => void;
  access: string;
  setAccess: (v: string) => void;
  fixed?: User;
}) {
  const users = useQuery({ queryKey: ["users"], queryFn: () => get<User[]>("/users"), enabled: !fixed });
  return (
    <>
      {!fixed && (
        <Field label="Owner (optional)" hint="The user this key belongs to. Deleting the user also deletes the key.">
          <select
            value={owner}
            onChange={(e) => {
              setOwner(e.target.value);
              setAccess(e.target.value ? "inherit" : "explicit");
            }}
          >
            <option value="">No owner (a service or script)</option>
            {(users.data ?? [])
              .filter((u) => u.status !== "pending_delete" || u.id === owner)
              .map((u) => (
                <option key={u.id} value={u.id}>
                  {u.name} ({u.ntfy_username})
                </option>
              ))}
          </select>
        </Field>
      )}
      {owner && (
        <Field
          label="Topics this key may publish to"
          hint="Following the owner changes by itself whenever the owner is given or loses read access to a topic."
        >
          <select value={access} onChange={(e) => setAccess(e.target.value)}>
            <option value="inherit">The topics its owner can read</option>
            <option value="explicit">Only topics I choose</option>
          </select>
        </Field>
      )}
    </>
  );
}

function expired(p: Publisher) {
  return !!p.expires_at && new Date(p.expires_at).getTime() < Date.now();
}

export function Publishers() {
  const navigate = useNavigate();
  const q = useQuery({ queryKey: ["publishers"], queryFn: () => get<Publisher[]>("/publishers") });
  const [creating, setCreating] = useState(false);
  const [key, setKey] = useState<{ publisher: Publisher; key: string } | null>(null);
  return (
    <Page
      title="Publishers"
      intro="Systems and people that send messages. Each has its own API key and may only post to the topics it is given."
      actions={
        <button className="btn primary" onClick={() => setCreating(true)}>
          New publisher
        </button>
      }
    >
      <Card flush>
        {!q.data ? (
          <Loading error={q.error} />
        ) : q.data.length === 0 ? (
          <div className="empty">No publishers yet. Nothing can be sent until one exists.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Owner</th>
                  <th>Status</th>
                  <th>Topics</th>
                  <th>Key</th>
                  <th>Last used</th>
                </tr>
              </thead>
              <tbody>
                {q.data.map((p) => (
                  <tr key={p.id} className="clickable" onClick={() => navigate(`/publishers/${p.id}`)}>
                    <td>
                      <Link to={`/publishers/${p.id}`} onClick={(e) => e.stopPropagation()}>
                        {p.name}
                      </Link>
                      {p.description && <div className="muted small">{p.description}</div>}
                    </td>
                    <td>
                      {p.owner_user_id ? (
                        <Link to={`/users/${p.owner_user_id}`} onClick={(e) => e.stopPropagation()}>
                          {p.owner_name}
                        </Link>
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                    <td>
                      <div className="row">
                        <Badge value={p.status} />
                        {expired(p) && <Badge value="key expired" kind="bad" />}
                      </div>
                    </td>
                    <td>{p.all_topics ? "All topics" : follows(p) ? `${p.topic_count} (follows owner)` : p.topic_count}</td>
                    <td className="mono">nmk_{p.key_id}_…</td>
                    <td className="muted">{ago(p.last_used_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {creating && (
        <CreatePublisher
          onClose={() => setCreating(false)}
          onCreated={(r) => {
            setCreating(false);
            setKey(r);
          }}
        />
      )}
      {key && (
        <KeyModal
          name={key.publisher.name}
          value={key.key}
          onClose={() => {
            navigate(`/publishers/${key.publisher.id}`);
            setKey(null);
          }}
        />
      )}
    </Page>
  );
}

export function KeyModal({ name, value, onClose }: { name: string; value: string; onClose: () => void }) {
  return (
    <Modal title={`API key for ${name}`} onClose={onClose}>
      <div className="notice warn" style={{ marginBottom: 14 }}>
        Copy this key now. Only a hash is stored, so it cannot be shown again; if it is lost, rotate the key.
      </div>
      <Field label="API key" hint={'Send it as "Authorization: Bearer <key>", or as the password of HTTP Basic auth.'}>
        <Secret value={value} />
      </Field>
      <div className="form-actions">
        <button className="btn primary" onClick={onClose}>
          I have copied it
        </button>
      </div>
    </Modal>
  );
}

export function CreatePublisher({
  onClose,
  onCreated,
  owner: fixedOwner,
}: {
  onClose: () => void;
  onCreated: (r: { publisher: Publisher; key: string }) => void;
  /** Set when the key is created from a user's page: the owner is then not a choice. */
  owner?: User;
}) {
  const [owner, setOwner] = useState(fixedOwner?.id ?? "");
  const [access, setAccess] = useState(fixedOwner ? "inherit" : "explicit");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [allTopics, setAllTopics] = useState(false);
  const [expires, setExpires] = useState("");
  return (
    <Modal title={fixedOwner ? `New publisher key for ${fixedOwner.name}` : "New publisher"} onClose={onClose}>
      <Form
        submit={fixedOwner ? "Create key" : "Create publisher"}
        onCancel={onClose}
        onSubmit={async () =>
          onCreated(
            await api("POST", "/publishers", {
              name,
              description,
              all_topics: allTopics,
              expires_at: localToISO(expires),
              owner_user_id: owner,
              topic_access: owner ? access : "explicit",
            }),
          )
        }
      >
        <Field label="Name" hint="Appears in the audit log and, if you choose, in the notification itself.">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} autoFocus required maxLength={100} />
        </Field>
        <Field label="Description (optional)">
          <input type="text" value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <OwnerFields owner={owner} setOwner={setOwner} access={access} setAccess={setAccess} fixed={fixedOwner} />
        <Field label="Key expires (optional)" hint="Leave empty for a key that works until it is rotated or disabled.">
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} />
        </Field>
        <div className="field">
          <Check checked={allTopics} onChange={setAllTopics}>
            May publish to every topic
            <div className="hint">Including topics created later. Leave off to choose topics one by one.</div>
          </Check>
        </div>
      </Form>
    </Modal>
  );
}

export function PublisherDetail() {
  const { id } = useParams();
  const navigate = useNavigate();
  const toast = useToast();
  const q = useQuery({ queryKey: ["publishers", id], queryFn: () => get<{ publisher: Publisher; permissions: Permission[]; inherited: Grant[] }>(`/publishers/${id}`) });
  const topics = useQuery({ queryKey: ["topics"], queryFn: () => get<Topic[]>("/topics") });
  const [editing, setEditing] = useState(false);
  const [key, setKey] = useState("");
  const [topicID, setTopicID] = useState("");
  const [override, setOverride] = useState<Permission | null>(null);
  const confirmDelete = useConfirmedDelete();

  const setStatus = useAction((status: string) => api("PATCH", `/publishers/${id}`, { status }));
  const rotate = useAction(() => api<{ key: string }>("POST", `/publishers/${id}/rotate-key`), { onSuccess: (r) => setKey(r.key) });
  const allow = useAction((topic: string) => api("PUT", "/permissions", { publisher_id: id, topic_id: topic }), {
    success: "Topic added",
    onSuccess: () => setTopicID(""),
  });

  if (!q.data) return <Loading error={q.error} />;
  const { publisher: p, permissions } = q.data;
  const allowed = new Set(permissions.map((x) => x.topic_id));
  // Topics the key reaches only through its owner; ones also listed explicitly show in the main table.
  const inherited = q.data.inherited.filter((g) => !allowed.has(g.topic_id));

  return (
    <Page
      title={p.name}
      intro={
        <>
          <Link to="/publishers">Publishers</Link> › {p.description || "API publisher"}
        </>
      }
      actions={
        <>
          <button className="btn" onClick={() => setEditing(true)}>
            Edit
          </button>
          <button className="btn" onClick={() => setStatus.mutate(p.status === "active" ? "disabled" : "active")}>
            {p.status === "active" ? "Disable" : "Enable"}
          </button>
          <button
            className="btn"
            disabled={rotate.isPending}
            onClick={() => window.confirm("Rotate the API key? The current key stops working immediately.") && rotate.mutate()}
          >
            Rotate key
          </button>
          <button
            className="btn danger"
            onClick={() => confirmDelete(`Delete ${p.name}? Its API key stops working. Past audit entries are kept.`, `/publishers/${p.id}`, () => navigate("/publishers"))}
          >
            Delete
          </button>
        </>
      }
    >
      <Card title="Details">
        <dl className="kv">
          <dt>Status</dt>
          <dd className="row">
            <Badge value={p.status} />
            {expired(p) && <Badge value="key expired" kind="bad" />}
          </dd>
          <dt>API key</dt>
          <dd className="mono">nmk_{p.key_id}_… (only a hash is stored)</dd>
          <dt>Key expires</dt>
          <dd>{p.expires_at ? when(p.expires_at) : "Never"}</dd>
          <dt>Owner</dt>
          <dd>{p.owner_user_id ? <Link to={`/users/${p.owner_user_id}`}>{p.owner_name}</Link> : "None (a service or script)"}</dd>
          <dt>Scope</dt>
          <dd>
            {p.all_topics
              ? "Every topic, including future ones"
              : follows(p)
                ? "The topics its owner can read, plus any added below"
                : "Only the topics listed below"}
          </dd>
          <dt>Sender shown as</dt>
          <dd>{describeSender(p.sender, "The topic's setting")}</dd>
          <dt>Last used</dt>
          <dd>{p.last_used_at ? `${when(p.last_used_at)} from ${p.last_used_ip || "unknown address"}` : "Never"}</dd>
          <dt>Created</dt>
          <dd>{when(p.created_at)}</dd>
        </dl>
      </Card>

      <Card title="Topics this publisher may post to" flush>
        {p.all_topics && <div className="card-body muted">This publisher may post to every topic. Topics listed here only matter for a per-topic sender override.</div>}
        {permissions.length === 0 && inherited.length === 0 && !p.all_topics && (
          <div className="empty">
            {follows(p) ? "The owner cannot read any topic yet, so every publish attempt will be refused." : "No topics yet. Every publish attempt will be refused."}
          </div>
        )}
        {inherited.length > 0 && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Topic (from the owner's read access)</th>
                  <th>ntfy topic name</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {inherited.map((g) => (
                  <tr key={g.topic_id}>
                    <td>
                      <Link to={`/topics/${g.topic_id}`}>{g.topic_name}</Link>
                    </td>
                    <td className="mono">{g.ntfy_topic}</td>
                    <td className="actions muted small">Follows {p.owner_name}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {permissions.length > 0 && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Topic</th>
                  <th>ntfy topic name</th>
                  <th>Sender shown as</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {permissions.map((perm) => (
                  <tr key={perm.topic_id}>
                    <td>
                      <Link to={`/topics/${perm.topic_id}`}>{perm.topic_name}</Link>
                    </td>
                    <td className="mono">{perm.ntfy_topic}</td>
                    <td>{describeSender(perm.sender, "Inherited")}</td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" onClick={() => setOverride(perm)}>
                        Sender override
                      </button>
                      <button
                        className="btn small danger"
                        onClick={() => confirmDelete(`Stop ${p.name} from publishing to ${perm.topic_name}?`, `/permissions/${p.id}/${perm.topic_id}`)}
                      >
                        Remove
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="card-body row" style={{ borderTop: "1px solid var(--border)" }}>
          <select value={topicID} onChange={(e) => setTopicID(e.target.value)} style={{ maxWidth: 320 }} aria-label="Topic to add">
            <option value="">Choose a topic…</option>
            {(topics.data ?? [])
              .filter((t) => !allowed.has(t.id) && t.status !== "deleting")
              .map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
          </select>
          <button className="btn primary" disabled={!topicID || allow.isPending} onClick={() => allow.mutate(topicID)}>
            Allow publishing
          </button>
        </div>
      </Card>

      {editing && <EditPublisher publisher={p} onClose={() => setEditing(false)} />}
      {key && <KeyModal name={p.name} value={key} onClose={() => setKey("")} />}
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

export function EditPublisher({ publisher: p, onClose }: { publisher: Publisher; onClose: () => void }) {
  const meta = useMeta();
  const [name, setName] = useState(p.name);
  const [description, setDescription] = useState(p.description);
  const [allTopics, setAllTopics] = useState(p.all_topics);
  const [expires, setExpires] = useState(isoToLocal(p.expires_at));
  const [sender, setSender] = useState<Sender | null>(p.sender);
  const [owner, setOwner] = useState(p.owner_user_id ?? "");
  const [access, setAccess] = useState<string>(p.topic_access);
  return (
    <Modal title="Edit publisher" onClose={onClose} wide>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          await api("PATCH", `/publishers/${p.id}`, {
            name,
            description,
            all_topics: allTopics,
            expires_at: localToISO(expires),
            sender,
            owner_user_id: owner || null,
            topic_access: owner ? access : "explicit",
          });
          onClose();
        }}
      >
        <Field label="Name">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} />
        </Field>
        <Field label="Description">
          <input type="text" value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <OwnerFields owner={owner} setOwner={setOwner} access={access} setAccess={setAccess} />
        <Field label="Key expires" hint="Leave empty for no expiry.">
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} />
        </Field>
        <div className="field">
          <Check checked={allTopics} onChange={setAllTopics}>
            May publish to every topic
          </Check>
        </div>
        <SenderEditor value={sender} onChange={setSender} meta={meta.data} allowInherit inheritLabel="Use each topic's setting" />
      </Form>
    </Modal>
  );
}
