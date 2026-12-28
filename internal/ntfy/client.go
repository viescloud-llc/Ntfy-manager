// Package ntfy is the only place that talks to the ntfy server.
//
// The admin endpoints under /v1/users are beta and undocumented. They were verified
// against ntfy 2.39.0 (see TestedVersion); re-check this file after an ntfy upgrade.
package ntfy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TestedVersion is the ntfy release this module was verified against.
const TestedVersion = "2.39.0"

const (
	PermRead  = "read-only"
	PermWrite = "write-only"
	PermRW    = "read-write"
	PermDeny  = "deny-all"

	// Everyone is ntfy's name for the anonymous user.
	Everyone = "*"

	codeUserExists   = 40901
	codeUserNotFound = 40031
)

var (
	// ErrUnreachable wraps network failures and 5xx answers: ntfy did not confirm anything.
	ErrUnreachable  = errors.New("ntfy is unreachable")
	ErrUnauthorized = errors.New("ntfy rejected the credentials")
	ErrForbidden    = errors.New("ntfy denied the request: the account lacks the required role or permission")
	ErrUserExists   = errors.New("user already exists in ntfy")
	ErrUserNotFound = errors.New("user does not exist in ntfy")
)

// Auth is one ntfy login: an access token, or a username and password.
type Auth struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Token    string `json:"token,omitempty"`
}

func (a Auth) Empty() bool { return a.Token == "" && a.Username == "" }

func (a Auth) apply(r *http.Request) {
	switch {
	case a.Token != "":
		r.Header.Set("Authorization", "Bearer "+a.Token)
	case a.Username != "":
		r.SetBasicAuth(a.Username, a.Password)
	}
}

// APIError is an error answer from ntfy.
type APIError struct {
	HTTP    int    `json:"http"`
	Code    int    `json:"code"`
	Message string `json:"error"`
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("ntfy error %d: %s", e.HTTP, e.Message)
	}
	return fmt.Sprintf("ntfy error %d", e.HTTP)
}

type Grant struct {
	Topic      string `json:"topic"`
	Permission string `json:"permission"`
}

type User struct {
	Username      string  `json:"username"`
	Role          string  `json:"role"`
	Grants        []Grant `json:"grants"`
	DefaultAccess string  `json:"default_access,omitempty"`
}

type Token struct {
	Token   string `json:"token"`
	Label   string `json:"label"`
	Expires int64  `json:"expires"`
}

type Account struct {
	Username string  `json:"username"`
	Role     string  `json:"role"`
	Tokens   []Token `json:"tokens"`
}

// Client talks to one ntfy server.
type Client struct {
	base string
	// api is for short management calls, pub for publishing (which may carry attachments).
	api *http.Client
	pub *http.Client
}

// New validates the base URL and returns a client.
func New(baseURL string) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("ntfy URL must look like https://ntfy.example.com")
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		base: baseURL,
		api:  &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRedirect},
		pub:  &http.Client{Timeout: 120 * time.Second, CheckRedirect: noRedirect},
	}, nil
}

func (c *Client) BaseURL() string { return c.base }

func (c *Client) call(ctx context.Context, auth Auth, method, path string, in any, hdr map[string]string, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	auth.apply(req)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("%w: unexpected answer from %s %s", ErrUnreachable, method, path)
			}
		}
		return nil
	}
	apiErr := &APIError{HTTP: resp.StatusCode}
	_ = json.Unmarshal(data, apiErr)
	apiErr.HTTP = resp.StatusCode
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w (%s %s)", ErrUnauthorized, method, path)
	case resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w (%s %s)", ErrForbidden, method, path)
	case apiErr.Code == codeUserExists:
		return ErrUserExists
	case apiErr.Code == codeUserNotFound:
		return ErrUserNotFound
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 300 && resp.StatusCode < 400:
		// 404 or a redirect on an API path means this is not the ntfy we expect.
		return fmt.Errorf("%w: %s %s answered HTTP %d", ErrUnreachable, method, path, resp.StatusCode)
	}
	return apiErr
}

// Health reports whether the server answers its health check.
func (c *Client) Health(ctx context.Context) error {
	var out struct {
		Healthy bool `json:"healthy"`
	}
	if err := c.call(ctx, Auth{}, http.MethodGet, "/v1/health", nil, nil, &out); err != nil {
		return err
	}
	if !out.Healthy {
		return fmt.Errorf("%w: server reports unhealthy", ErrUnreachable)
	}
	return nil
}

// ListUsers returns every ntfy user with its grants. Requires an admin login.
func (c *Client) ListUsers(ctx context.Context, admin Auth) ([]User, error) {
	var out []User
	err := c.call(ctx, admin, http.MethodGet, "/v1/users", nil, nil, &out)
	return out, err
}

// CreateUser adds a regular user. It returns ErrUserExists if the name is taken.
func (c *Client) CreateUser(ctx context.Context, admin Auth, username, password string) error {
	return c.call(ctx, admin, http.MethodPost, "/v1/users",
		map[string]string{"username": username, "password": password}, nil, nil)
}

// SetPassword replaces a user's password. Tokens and open streams are not affected.
func (c *Client) SetPassword(ctx context.Context, admin Auth, username, password string) error {
	return c.call(ctx, admin, http.MethodPut, "/v1/users",
		map[string]string{"username": username, "password": password}, nil, nil)
}

// DeleteUser removes a user and closes its streams. A user that is already gone counts as success.
func (c *Client) DeleteUser(ctx context.Context, admin Auth, username string) error {
	err := c.call(ctx, admin, http.MethodDelete, "/v1/users", map[string]string{"username": username}, nil, nil)
	if errors.Is(err, ErrUserNotFound) {
		return nil
	}
	return err
}

// SetAccess grants a permission on a topic. Safe to repeat.
func (c *Client) SetAccess(ctx context.Context, admin Auth, username, topic, permission string) error {
	return c.call(ctx, admin, http.MethodPut, "/v1/users/access",
		map[string]string{"username": username, "topic": topic, "permission": permission}, nil, nil)
}

// ResetAccess deletes the grant for a topic, which also closes open streams. Safe to repeat;
// a user that no longer exists counts as success.
func (c *Client) ResetAccess(ctx context.Context, admin Auth, username, topic string) error {
	err := c.call(ctx, admin, http.MethodDelete, "/v1/users/access",
		map[string]string{"username": username, "topic": topic}, nil, nil)
	if errors.Is(err, ErrUserNotFound) {
		return nil
	}
	return err
}

// Account returns the account that auth logs in as, including its tokens.
func (c *Client) Account(ctx context.Context, auth Auth) (*Account, error) {
	var out Account
	if err := c.call(ctx, auth, http.MethodGet, "/v1/account", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateToken creates an access token for the account auth logs in as. A zero expiry means never.
func (c *Client) CreateToken(ctx context.Context, auth Auth, label string, expires time.Time) (*Token, error) {
	var unix int64
	if !expires.IsZero() {
		unix = expires.Unix()
	}
	var out Token
	err := c.call(ctx, auth, http.MethodPost, "/v1/account/token",
		map[string]any{"label": label, "expires": unix}, nil, &out)
	if err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, fmt.Errorf("%w: token answer had no token", ErrUnreachable)
	}
	return &out, nil
}

// UpdateToken changes the label and expiry of one of the account's tokens. A zero expiry
// means the token never expires.
func (c *Client) UpdateToken(ctx context.Context, auth Auth, token, label string, expires time.Time) error {
	var unix int64
	if !expires.IsZero() {
		unix = expires.Unix()
	}
	return c.call(ctx, auth, http.MethodPatch, "/v1/account/token",
		map[string]any{"token": token, "label": label, "expires": unix}, nil, nil)
}

// DeleteToken removes one of the account's tokens.
func (c *Client) DeleteToken(ctx context.Context, auth Auth, token string) error {
	return c.call(ctx, auth, http.MethodDelete, "/v1/account/token", nil, map[string]string{"X-Token": token}, nil)
}

// PublishRequest is a publish call to forward. Path starts with a slash.
type PublishRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// PublishResponse is ntfy's answer, passed back to the publisher unchanged.
type PublishResponse struct {
	Status      int
	ContentType string
	Body        []byte
}

// Publish forwards a message with the publishing account. An error means ntfy gave no usable
// answer; a non-2xx PublishResponse means ntfy answered and refused.
func (c *Client) Publish(ctx context.Context, auth Auth, p PublishRequest) (*PublishResponse, error) {
	req, err := http.NewRequestWithContext(ctx, p.Method, c.base+p.Path, bytes.NewReader(p.Body))
	if err != nil {
		return nil, err
	}
	for k, vs := range p.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	auth.apply(req)
	resp, err := c.pub.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if resp.StatusCode >= 500 || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%w: publish answered HTTP %d", ErrUnreachable, resp.StatusCode)
	}
	return &PublishResponse{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: data}, nil
}
