import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, get, type Grant, type Publisher, type SubscribeInfo, type Topic, type User, type UserToken } from "../api";
import { Badge, Card, CredentialModal, Field, Form, Loading, Modal, Page, ago, isoToLocal, localToISO, useAction, useConfirmedDelete, when } from "../ui";
import { CreatePublisher, EditPublisher, KeyModal } from "./Publishers";

interface Shown {
  title: string;
  username: string;
  password?: string;
  token?: string;
  subscribe?: SubscribeInfo;
}

export function Users() {
  const navigate = useNavigate();
  const q = useQuery({ queryKey: ["users"], queryFn: () => get<User[]>("/users") });
  const [creating, setCreating] = useState(false);
  const [shown, setShown] = useState<(Shown & { id: string }) | null>(null);

  return (
    <Page
      title="Users"
      intro="People who subscribe. Each one gets a read-only ntfy login; what they can read is set by their topic grants."
      actions={
        <button className="btn primary" onClick={() => setCreating(true)}>
          New user
        </button>
      }
    >
      <Card flush>
        {!q.data ? (
          <Loading error={q.error} />
        ) : q.data.length === 0 ? (
          <div className="empty">No users yet. Create one to hand out a subscriber login.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>ntfy username</th>
                  <th>Status</th>
                  <th className="num">Topics</th>
                  <th>Created</th>
                </tr>
              </thead>
              <tbody>
                {q.data.map((u) => (
                  <tr key={u.id} className="clickable" onClick={() => navigate(`/users/${u.id}`)}>
                    <td>
                      <Link to={`/users/${u.id}`} onClick={(e) => e.stopPropagation()}>
                        {u.name}
                      </Link>
                    </td>
                    <td className="mono">{u.ntfy_username}</td>
                    <td>
                      <div className="row">
                        <Badge value={u.status} />
                        {u.origin === "adopted" && <Badge value="adopted" kind="info" />}
                        {u.needs_reset && <Badge value="needs password reset" kind="warn" />}
                      </div>
                    </td>
                    <td className="num">{u.grant_count}</td>
                    <td className="muted">{when(u.created_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {creating && (
        <CreateUser
          onClose={() => setCreating(false)}
          onCreated={(r) => {
            setCreating(false);
            setShown({ id: r.user.id, title: `Login for ${r.user.name}`, username: r.user.ntfy_username, password: r.password, subscribe: r.subscribe });
          }}
        />
      )}
      {shown && (
        <CredentialModal
          {...shown}
          onClose={() => {
            navigate(`/users/${shown.id}`);
            setShown(null);
          }}
        />
      )}
    </Page>
  );
}

function CreateUser({ onClose, onCreated }: { onClose: () => void; onCreated: (r: { user: User; password: string; subscribe: SubscribeInfo }) => void }) {
  const [name, setName] = useState("");
  const [username, setUsername] = useState("");
  const [note, setNote] = useState("");
  return (
    <Modal title="New user" onClose={onClose}>
      <Form submit="Create user" onCancel={onClose} onSubmit={async () => onCreated(await api("POST", "/users", { name, username, note }))}>
        <Field label="Name" hint="Who this login is for. Only shown here.">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} autoFocus required />
        </Field>
        <Field label="ntfy username (optional)" hint="Leave empty to generate one from the name.">
          <input type="text" value={username} onChange={(e) => setUsername(e.target.value)} pattern="[-_.@a-zA-Z0-9]{1,64}" />
        </Field>
        <Field label="Note (optional)">
          <input type="text" value={note} onChange={(e) => setNote(e.target.value)} />
        </Field>
        <p className="muted small">The user is created in ntfy straight away, and a password is shown once on the next screen.</p>
      </Form>
    </Modal>
  );
}

export function UserDetail() {
  const { id } = useParams();
  const navigate = useNavigate();
  const q = useQuery({
    queryKey: ["users", id],
    queryFn: () => get<{ user: User; grants: Grant[]; tokens: UserToken[]; publishers: Publisher[]; subscribe: SubscribeInfo }>(`/users/${id}`),
    refetchInterval: (query) => (query.state.data && query.state.data.user.status !== "active" ? 5000 : false),
  });
  const topics = useQuery({ queryKey: ["topics"], queryFn: () => get<Topic[]>("/topics") });
  const [shown, setShown] = useState<Shown | null>(null);
  const [editing, setEditing] = useState(false);
  const [issuing, setIssuing] = useState(false);
  const [addingKey, setAddingKey] = useState(false);
  const [editingToken, setEditingToken] = useState<UserToken | null>(null);
  const [editingKey, setEditingKey] = useState<Publisher | null>(null);
  const setKeyStatus = useAction((p: Publisher) => api("PATCH", `/publishers/${p.id}`, { status: p.status === "active" ? "disabled" : "active" }));
  const [newKey, setNewKey] = useState<{ publisher: Publisher; key: string } | null>(null);
  const [topicID, setTopicID] = useState("");
  const confirmDelete = useConfirmedDelete();

  const reset = useAction(() => api<{ password: string; subscribe: SubscribeInfo }>("POST", `/users/${id}/reset-password`), {
    onSuccess: (r) => q.data && setShown({ title: "New password", username: q.data.user.ntfy_username, password: r.password, subscribe: r.subscribe }),
  });
  const grantWrite = useAction((g: Grant) => api("PATCH", `/grants/${g.user_id}/${g.topic_id}`, { can_write: !g.can_write }), { success: "Access updated" });
  const grant = useAction((topic: string) => api("PUT", "/grants", { user_id: id, topic_id: topic }), {
    success: "Access granted",
    onSuccess: () => setTopicID(""),
  });

  if (!q.data) return <Loading error={q.error} />;
  const { user, grants, tokens, publishers } = q.data;
  const granted = new Set(grants.map((g) => g.topic_id));
  const available = (topics.data ?? []).filter((t) => !granted.has(t.id) && t.status !== "deleting");
  const active = user.status === "active";

  return (
    <Page
      title={user.name}
      intro={
        <>
          <Link to="/users">Users</Link> › <span className="mono">{user.ntfy_username}</span>
        </>
      }
      actions={
        <>
          <button className="btn" onClick={() => setEditing(true)}>
            Edit
          </button>
          <button
            className="btn"
            title="Stop managing this user but leave the ntfy account and its access as they are"
            onClick={() =>
              confirmDelete(
                `Stop managing ${user.ntfy_username}? The ntfy account and its current access stay as they are; the manager just forgets it.` +
                  (publishers.length > 0 ? ` Their ${publishers.length} publisher key(s) are deleted.` : ""),
                `/users/${user.id}?keep_in_ntfy=true`,
                () => navigate("/users"),
              )
            }
          >
            Stop managing
          </button>
          <button
            className="btn danger"
            onClick={() =>
              confirmDelete(
                `Delete ${user.name}? The ntfy account is removed and any open subscription ends immediately.` +
                  (publishers.length > 0 ? ` Their ${publishers.length} publisher key(s) are deleted too.` : ""), `/users/${user.id}`, () => navigate("/users"))
            }
          >
            Delete
          </button>
        </>
      }
    >
      {!active && (
        <div className="notice warn">
          This user is <strong>{user.status.replace(/_/g, " ")}</strong>: the change is recorded but ntfy has not confirmed it yet. It is retried
          automatically. {user.last_error && <>Last error: {user.last_error}</>}
        </div>
      )}
      {active && user.needs_reset && (
        <div className="notice warn">
          Nobody has this user's current password (the account was recreated or re-keyed). Reset the password to hand out a working login.
        </div>
      )}

      <div className="grid-2">
        <Card title="Login">
          <dl className="kv" style={{ marginBottom: 14 }}>
            <dt>ntfy server</dt>
            <dd className="mono">{q.data.subscribe.ntfy_url ?? "—"}</dd>
            <dt>Username</dt>
            <dd className="mono">{user.ntfy_username}</dd>
            <dt>Status</dt>
            <dd className="row">
              <Badge value={user.status} />
              {user.origin === "adopted" && <Badge value="adopted" kind="info" />}
            </dd>
            {user.note && (
              <>
                <dt>Note</dt>
                <dd>{user.note}</dd>
              </>
            )}
            <dt>Created</dt>
            <dd>{when(user.created_at)}</dd>
          </dl>
          <button
            className="btn"
            disabled={!active || reset.isPending}
            onClick={() => window.confirm("Set a new random password? The current password stops working. Access tokens keep working.") && reset.mutate()}
          >
            Reset password
          </button>
        </Card>

        <Card
          title="Access tokens"
          actions={
            <button className="btn small" disabled={!active || !user.can_issue_tokens} onClick={() => setIssuing(true)}>
              Issue token
            </button>
          }
          flush
        >
          {!user.can_issue_tokens && (
            <div className="card-body muted">
              The manager cannot issue tokens for this user yet. Reset the password once; that is the only moment the manager can set up its own
              access to the account.
            </div>
          )}
          {user.can_issue_tokens && tokens.length === 0 && <div className="empty">No tokens issued. A token lets a device subscribe without the password.</div>}
          {tokens.length > 0 && (
            <table>
              <thead>
                <tr>
                  <th>Label</th>
                  <th>Token</th>
                  <th>Expires</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {tokens.map((t) => (
                  <tr key={t.id}>
                    <td>{t.label}</td>
                    <td className="mono">{t.hint}</td>
                    <td>{t.expires_at ? when(t.expires_at) : "Never"}</td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" disabled={!active || !user.can_issue_tokens} onClick={() => setEditingToken(t)}>
                        Edit
                      </button>
                      <button
                        className="btn small danger"
                        onClick={() => confirmDelete(`Revoke the token "${t.label}"? Devices using it lose access.`, `/users/${user.id}/tokens/${t.id}`)}
                      >
                        Revoke
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card>
      </div>

      <Card title="Topics this user can read" flush>
        {grants.length === 0 ? (
          <div className="empty">No access yet. Without a grant the login cannot read anything.</div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Topic</th>
                  <th>ntfy topic name</th>
                  <th>Status</th>
                  <th>Direct write to ntfy</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {grants.map((g) => (
                  <tr key={g.topic_id}>
                    <td>
                      <Link to={`/topics/${g.topic_id}`}>{g.topic_name}</Link>
                    </td>
                    <td className="mono">{g.ntfy_topic}</td>
                    <td>
                      <Badge value={g.status} />
                      {g.status !== "active" && g.last_error && <div className="muted small">{g.last_error}</div>}
                    </td>
                    <td>
                      {g.direct_write !== "off" ? (
                        <span className="muted small">Yes, by the topic's setting</span>
                      ) : (
                        <span className="row">
                          <Badge value={g.can_write ? "allowed" : "no"} kind={g.can_write ? "warn" : undefined} />
                          <button
                            className="btn small"
                            disabled={g.status === "pending_revoke" || grantWrite.isPending}
                            onClick={() =>
                              window.confirm(
                                g.can_write
                                  ? `Stop ${user.name} from publishing to ${g.topic_name} on ntfy itself?`
                                  : `Let ${user.name} publish to ${g.topic_name} on ntfy itself? Those messages skip the manager: no rules, no sender label, no audit log entry.`,
                              ) && grantWrite.mutate(g)
                            }
                          >
                            {g.can_write ? "Stop direct write" : "Allow direct write"}
                          </button>
                        </span>
                      )}
                    </td>
                    <td className="actions">
                      <button
                        className="btn small danger"
                        onClick={() =>
                          confirmDelete(`Revoke ${user.name}'s access to ${g.topic_name}? An open subscription ends immediately.`, `/grants/${user.id}/${g.topic_id}`)
                        }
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
        <div className="card-body row" style={{ borderTop: "1px solid var(--border)" }}>
          <select value={topicID} onChange={(e) => setTopicID(e.target.value)} style={{ maxWidth: 320 }} aria-label="Topic to grant">
            <option value="">Choose a topic…</option>
            {available.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
          <button className="btn primary" disabled={!topicID || grant.isPending || user.status === "pending_delete"} onClick={() => grant.mutate(topicID)}>
            Grant read access
          </button>
        </div>
      </Card>

      <Card
        title="Publisher keys"
        actions={
          <button className="btn small" disabled={user.status === "pending_delete"} onClick={() => setAddingKey(true)}>
            New key
          </button>
        }
        flush
      >
        {publishers.length === 0 ? (
          <div className="empty">
            No keys. A key lets this user send messages through the manager; by default it may publish to the topics the user can read.
          </div>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Status</th>
                  <th>May publish to</th>
                  <th>Key</th>
                  <th>Last used</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {publishers.map((p) => (
                  <tr key={p.id}>
                    <td>
                      <Link to={`/publishers/${p.id}`}>{p.name}</Link>
                    </td>
                    <td>
                      <Badge value={p.status} />
                    </td>
                    <td>
                      {p.all_topics
                        ? "Every topic"
                        : p.topic_access === "inherit"
                          ? "The topics above, plus any added on the key"
                          : `Only chosen topics (${p.topic_count})`}
                    </td>
                    <td className="mono">nmk_{p.key_id}_…</td>
                    <td className="muted">{ago(p.last_used_at)}</td>
                    <td className="actions row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn small" onClick={() => setEditingKey(p)}>
                        Edit
                      </button>
                      <button className="btn small" disabled={setKeyStatus.isPending} onClick={() => setKeyStatus.mutate(p)}>
                        {p.status === "active" ? "Disable" : "Enable"}
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {editing && <EditUser user={user} onClose={() => setEditing(false)} />}
      {editingToken && <EditToken userID={user.id} token={editingToken} onClose={() => setEditingToken(null)} />}
      {editingKey && <EditPublisher publisher={editingKey} onClose={() => setEditingKey(null)} />}
      {addingKey && (
        <CreatePublisher
          owner={user}
          onClose={() => setAddingKey(false)}
          onCreated={(r) => {
            setAddingKey(false);
            setNewKey(r);
          }}
        />
      )}
      {newKey && <KeyModal name={newKey.publisher.name} value={newKey.key} onClose={() => setNewKey(null)} />}
      {issuing && (
        <IssueToken
          userID={user.id}
          onClose={() => setIssuing(false)}
          onIssued={(r) => {
            setIssuing(false);
            setShown({ title: "New access token", username: user.ntfy_username, token: r.token, subscribe: r.subscribe });
          }}
        />
      )}
      {shown && <CredentialModal {...shown} onClose={() => setShown(null)} />}
    </Page>
  );
}

function EditUser({ user, onClose }: { user: User; onClose: () => void }) {
  const [name, setName] = useState(user.name);
  const [note, setNote] = useState(user.note);
  return (
    <Modal title="Edit user" onClose={onClose}>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          await api("PATCH", `/users/${user.id}`, { name, note });
          onClose();
        }}
      >
        <Field label="Name">
          <input type="text" value={name} onChange={(e) => setName(e.target.value)} required />
        </Field>
        <Field label="Note">
          <input type="text" value={note} onChange={(e) => setNote(e.target.value)} />
        </Field>
        <p className="muted small">The ntfy username cannot be changed; ntfy has no rename.</p>
      </Form>
    </Modal>
  );
}

function IssueToken({ userID, onClose, onIssued }: { userID: string; onClose: () => void; onIssued: (r: { token: string; subscribe: SubscribeInfo }) => void }) {
  const [label, setLabel] = useState("");
  const [expires, setExpires] = useState("");
  return (
    <Modal title="Issue access token" onClose={onClose}>
      <Form submit="Issue token" onCancel={onClose} onSubmit={async () => onIssued(await api("POST", `/users/${userID}/tokens`, { label, expires_at: localToISO(expires) }))}>
        <Field label="Label" hint="What the token is for, e.g. the device name.">
          <input type="text" value={label} onChange={(e) => setLabel(e.target.value)} autoFocus required />
        </Field>
        <Field label="Expires (optional)" hint="Leave empty for a token that never expires.">
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} />
        </Field>
      </Form>
    </Modal>
  );
}

function EditToken({ userID, token, onClose }: { userID: string; token: UserToken; onClose: () => void }) {
  const [label, setLabel] = useState(token.label);
  const [expires, setExpires] = useState(isoToLocal(token.expires_at));
  return (
    <Modal title="Edit access token" onClose={onClose}>
      <Form
        submit="Save"
        onCancel={onClose}
        onSubmit={async () => {
          await api("PATCH", `/users/${userID}/tokens/${token.id}`, { label, expires_at: localToISO(expires) });
          onClose();
        }}
      >
        <Field label="Label">
          <input type="text" value={label} onChange={(e) => setLabel(e.target.value)} autoFocus required />
        </Field>
        <Field label="Expires" hint="Leave empty for a token that never expires.">
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} />
        </Field>
        <p className="muted small">The token itself does not change, so devices using it keep working.</p>
      </Form>
    </Modal>
  );
}
