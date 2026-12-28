// Package manager applies changes to PostgreSQL and ntfy together: it records the intended
// state, applies it to ntfy, and marks it active, with a worker and a reconciler for what fails.
package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"

	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/secret"
	"ntfy-manager/internal/store"
)

var (
	ErrNotConfigured  = errors.New("the ntfy connection is not configured yet")
	ErrSecretMismatch = errors.New("stored ntfy credentials cannot be decrypted with the current APP_SECRET; enter the ntfy connection again in Settings")
)

// PublisherAccount is the ntfy username the manager creates for publishing when asked to.
const PublisherAccount = "ntfy-manager-publisher"

const (
	settingNtfy    = "ntfy"
	settingGeneral = "general"
	settingCanary  = "secret_check"
	canaryText     = "ntfy-manager"
	mgmtLabel      = "ntfy-manager"
)

// PendingError means the change is recorded and will be retried, but ntfy has not applied it yet.
type PendingError struct{ Err error }

func (e *PendingError) Error() string {
	return "recorded but not yet applied to ntfy (it will be retried automatically): " + e.Err.Error()
}
func (e *PendingError) Unwrap() error { return e.Err }

// InputError is a problem with what the caller sent.
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func badInput(format string, args ...any) error {
	return &InputError{Msg: fmt.Sprintf(format, args...)}
}

// NtfySettings is the non-secret part of the ntfy connection.
type NtfySettings struct {
	BaseURL           string `json:"base_url"`
	PublicURL         string `json:"public_url"`
	AdminUsername     string `json:"admin_username"`
	PublisherUsername string `json:"publisher_username"`
	// PublisherManaged is true when the manager created the publishing account itself.
	PublisherManaged bool `json:"publisher_managed"`
}

type ntfySecrets struct {
	Admin     ntfy.Auth `json:"admin"`
	Publisher ntfy.Auth `json:"publisher"`
}

// Conn is a ready-to-use ntfy connection.
type Conn struct {
	Client    *ntfy.Client
	Admin     ntfy.Auth
	Publisher ntfy.Auth
	Settings  NtfySettings
}

// General holds the settings that are not secret.
type General struct {
	ReconcileIntervalMinutes int          `json:"reconcile_interval_minutes"`
	ReconcileMode            string       `json:"reconcile_mode"` // repair | report
	AuditRetentionDays       int          `json:"audit_retention_days"`
	AuditStoreContent        bool         `json:"audit_store_content"`
	Sender                   store.Sender `json:"sender"`
	// PublishURL is the public address of the publish port, shown in the UI's examples.
	PublishURL string `json:"publish_url"`
}

func defaultGeneral() General {
	return General{ReconcileIntervalMinutes: 15, ReconcileMode: "repair", Sender: store.Sender{Mode: "hidden"}}
}

type Service struct {
	Pool *store.Pool
	Box  *secret.Box

	// ntfyMu serialises every change made to ntfy. The app runs as a single instance.
	ntfyMu sync.Mutex

	mu             sync.RWMutex
	conn           *Conn
	secretMismatch bool
	general        *General

	kick chan struct{}
}

func New(pool *store.Pool, box *secret.Box) *Service {
	return &Service{Pool: pool, Box: box, kick: make(chan struct{}, 1)}
}

// CheckSecret verifies at startup that APP_SECRET is the one the stored secrets were encrypted with.
func (s *Service) CheckSecret(ctx context.Context) error {
	_, enc, found, err := store.GetSetting(ctx, s.Pool, settingCanary)
	if err != nil {
		return err
	}
	if !found {
		return s.writeCanary(ctx)
	}
	if _, err := s.Box.Open(enc); err != nil {
		s.mu.Lock()
		s.secretMismatch = true
		s.mu.Unlock()
		log.Printf("WARNING: APP_SECRET does not match the one used before. Stored ntfy credentials are unreadable; " +
			"log in and enter the ntfy connection again under Settings.")
	}
	return nil
}

func (s *Service) writeCanary(ctx context.Context) error {
	enc, err := s.Box.Seal([]byte(canaryText))
	if err != nil {
		return err
	}
	return store.PutSetting(ctx, s.Pool, settingCanary, map[string]any{}, enc)
}

// SecretMismatch reports whether stored secrets are unreadable with the current APP_SECRET.
func (s *Service) SecretMismatch() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.secretMismatch
}

// Conn returns the configured ntfy connection.
func (s *Service) Conn(ctx context.Context) (*Conn, error) {
	s.mu.RLock()
	conn, mismatch := s.conn, s.secretMismatch
	s.mu.RUnlock()
	if mismatch {
		return nil, ErrSecretMismatch
	}
	if conn != nil {
		return conn, nil
	}
	value, enc, found, err := store.GetSetting(ctx, s.Pool, settingNtfy)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotConfigured
	}
	var settings NtfySettings
	if err := json.Unmarshal(value, &settings); err != nil {
		return nil, err
	}
	plain, err := s.Box.Open(enc)
	if err != nil {
		return nil, ErrSecretMismatch
	}
	var secrets ntfySecrets
	if err := json.Unmarshal(plain, &secrets); err != nil {
		return nil, err
	}
	client, err := ntfy.New(settings.BaseURL)
	if err != nil {
		return nil, err
	}
	conn = &Conn{Client: client, Admin: secrets.Admin, Publisher: secrets.Publisher, Settings: settings}
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	return conn, nil
}

// Settings returns the non-secret connection settings, or nil when nothing is configured.
func (s *Service) Settings(ctx context.Context) (*NtfySettings, error) {
	value, _, found, err := store.GetSetting(ctx, s.Pool, settingNtfy)
	if err != nil || !found {
		return nil, err
	}
	var out NtfySettings
	if err := json.Unmarshal(value, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ConnInput is what the admin enters for the ntfy connection. Blank admin credentials, or
// publisher mode "keep", reuse what is stored.
type ConnInput struct {
	BaseURL       string    `json:"base_url"`
	PublicURL     string    `json:"public_url"`
	Admin         ntfy.Auth `json:"admin"`
	PublisherMode string    `json:"publisher_mode"` // auto | manual | keep
	Publisher     ntfy.Auth `json:"publisher"`
}

// ConnReport is the outcome of checking a connection.
type ConnReport struct {
	OK            bool     `json:"ok"`
	AdminUsername string   `json:"admin_username"`
	DefaultAccess string   `json:"default_access"`
	UserCount     int      `json:"user_count"`
	Errors        []string `json:"errors"`
	Warnings      []string `json:"warnings"`
}

type checked struct {
	client    *ntfy.Client
	settings  NtfySettings
	secrets   ntfySecrets
	users     []ntfy.User
	pubManual bool
	pubAuto   bool
}

// check validates the input against the live server without changing anything.
func (s *Service) check(ctx context.Context, in ConnInput) (*ConnReport, *checked) {
	rep := &ConnReport{Errors: []string{}, Warnings: []string{}}
	fail := func(format string, args ...any) (*ConnReport, *checked) {
		rep.Errors = append(rep.Errors, fmt.Sprintf(format, args...))
		return rep, nil
	}
	existing, _ := s.Conn(ctx)
	if strings.TrimSpace(in.BaseURL) == "" && existing != nil {
		in.BaseURL = existing.Settings.BaseURL
	}
	client, err := ntfy.New(in.BaseURL)
	if err != nil {
		return fail("%v", err)
	}
	c := &checked{client: client}
	c.settings.BaseURL = client.BaseURL()
	c.settings.PublicURL = strings.TrimRight(strings.TrimSpace(in.PublicURL), "/")
	if c.settings.PublicURL == "" {
		c.settings.PublicURL = c.settings.BaseURL
	}

	c.secrets.Admin = in.Admin
	if in.Admin.Empty() {
		if existing == nil {
			return fail("enter the ntfy admin username and password, or an admin access token")
		}
		c.secrets.Admin = existing.Admin
	}
	if err := client.Health(ctx); err != nil {
		return fail("cannot reach ntfy at %s: %v", client.BaseURL(), err)
	}
	acct, err := client.Account(ctx, c.secrets.Admin)
	if err != nil {
		return fail("admin login failed: %v", err)
	}
	if acct.Role != "admin" {
		return fail("the account %q is not an ntfy admin (role %q)", acct.Username, acct.Role)
	}
	rep.AdminUsername = acct.Username
	c.settings.AdminUsername = acct.Username
	c.users, err = client.ListUsers(ctx, c.secrets.Admin)
	if err != nil {
		return fail("the admin API (/v1/users) is not usable: %v", err)
	}
	rep.UserCount = len(c.users)
	for _, u := range c.users {
		if u.Username == ntfy.Everyone {
			rep.DefaultAccess = u.DefaultAccess
			if u.DefaultAccess != ntfy.PermDeny {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf(
					"ntfy's default access is %q. Set auth-default-access to deny-all in the ntfy config and restart it; until then anyone can bypass the manager.",
					u.DefaultAccess))
			}
			public, _ := s.publicTopics(ctx)
			for _, g := range u.Grants {
				if _, ours := public[g.Topic]; ours {
					continue // opened on purpose, from the topic's page
				}
				if g.Permission != ntfy.PermDeny {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("anonymous visitors have %s access to topic %q", g.Permission, g.Topic))
				}
			}
		}
	}

	switch in.PublisherMode {
	case "auto":
		c.pubAuto = true
		c.settings.PublisherUsername = PublisherAccount
		c.settings.PublisherManaged = true
	case "manual":
		if in.Publisher.Empty() {
			return fail("enter the publishing account's username and password, or its access token")
		}
		pub, err := client.Account(ctx, in.Publisher)
		if err != nil {
			return fail("publishing account login failed: %v", err)
		}
		if pub.Role == "admin" || pub.Username == acct.Username {
			return fail("the publishing account must be a separate, non-admin ntfy user")
		}
		c.pubManual = true
		c.secrets.Publisher = in.Publisher
		c.settings.PublisherUsername = pub.Username
		if !hasGrant(c.users, pub.Username, ntfy.Everyone, ntfy.PermWrite) {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf(
				"the publishing account %q has no write-only grant on topic \"*\"; it will be added when you save", pub.Username))
		}
	case "keep", "":
		if existing == nil || existing.Publisher.Empty() {
			return fail("choose how the manager should publish: let it create its own account, or enter one")
		}
		c.secrets.Publisher = existing.Publisher
		c.settings.PublisherUsername = existing.Settings.PublisherUsername
		c.settings.PublisherManaged = existing.Settings.PublisherManaged
	default:
		return fail("unknown publisher mode %q", in.PublisherMode)
	}
	rep.OK = true
	return rep, c
}

func hasGrant(users []ntfy.User, username, topic, perm string) bool {
	for _, u := range users {
		if u.Username != username {
			continue
		}
		for _, g := range u.Grants {
			if g.Topic == topic && g.Permission == perm {
				return true
			}
		}
	}
	return false
}

// TestConnection checks the input and changes nothing.
func (s *Service) TestConnection(ctx context.Context, in ConnInput) *ConnReport {
	rep, _ := s.check(ctx, in)
	return rep
}

// SaveConnection checks the input, prepares the publishing account, and stores the connection encrypted.
func (s *Service) SaveConnection(ctx context.Context, actor store.Actor, in ConnInput) (*ConnReport, error) {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()

	rep, c := s.check(ctx, in)
	if !rep.OK {
		return rep, nil
	}
	if c.pubAuto {
		password := secret.Token(32)
		err := c.client.CreateUser(ctx, c.secrets.Admin, PublisherAccount, password)
		if errors.Is(err, ntfy.ErrUserExists) {
			err = c.client.SetPassword(ctx, c.secrets.Admin, PublisherAccount, password)
		}
		if err != nil {
			return nil, fmt.Errorf("create the publishing account: %w", err)
		}
		// Use a token from here on, so the password never needs to be kept.
		tok, err := c.client.CreateToken(ctx, ntfy.Auth{Username: PublisherAccount, Password: password}, mgmtLabel, noExpiry)
		if err != nil {
			return nil, fmt.Errorf("create a token for the publishing account: %w", err)
		}
		c.secrets.Publisher = ntfy.Auth{Token: tok.Token}
	}
	if c.pubAuto || c.pubManual {
		if err := c.client.SetAccess(ctx, c.secrets.Admin, c.settings.PublisherUsername, ntfy.Everyone, ntfy.PermWrite); err != nil {
			return nil, fmt.Errorf("grant the publishing account write access: %w", err)
		}
	}
	plain, err := json.Marshal(c.secrets)
	if err != nil {
		return nil, err
	}
	enc, err := s.Box.Seal(plain)
	if err != nil {
		return nil, err
	}
	if err := store.PutSetting(ctx, s.Pool, settingNtfy, c.settings, enc); err != nil {
		return nil, err
	}
	if s.SecretMismatch() {
		// Tokens encrypted with the old secret are unreadable; drop them so users can be re-keyed.
		if _, err := s.Pool.Exec(ctx, "UPDATE users SET mgmt_token = NULL, needs_reset = true WHERE mgmt_token IS NOT NULL"); err != nil {
			return nil, err
		}
		if err := s.writeCanary(ctx); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	s.secretMismatch = false
	s.conn = &Conn{Client: c.client, Admin: c.secrets.Admin, Publisher: c.secrets.Publisher, Settings: c.settings}
	s.mu.Unlock()

	store.Audit(ctx, s.Pool, actor, "settings.ntfy", "settings", "", c.settings.BaseURL, store.ResultOK, map[string]any{
		"admin_username": c.settings.AdminUsername, "publisher_username": c.settings.PublisherUsername,
	})
	s.Kick()
	return rep, nil
}

// General returns the general settings, with defaults for anything unset.
func (s *Service) General(ctx context.Context) (General, error) {
	s.mu.RLock()
	cached := s.general
	s.mu.RUnlock()
	if cached != nil {
		return *cached, nil
	}
	g := defaultGeneral()
	value, _, found, err := store.GetSetting(ctx, s.Pool, settingGeneral)
	if err != nil {
		return g, err
	}
	if found {
		if err := json.Unmarshal(value, &g); err != nil {
			return g, err
		}
	}
	s.mu.Lock()
	s.general = &g
	s.mu.Unlock()
	return g, nil
}

// SaveGeneral validates and stores the general settings.
func (s *Service) SaveGeneral(ctx context.Context, actor store.Actor, g General) error {
	if g.ReconcileMode != "repair" && g.ReconcileMode != "report" {
		return badInput("reconcile mode must be repair or report")
	}
	if g.ReconcileIntervalMinutes < 0 || g.AuditRetentionDays < 0 {
		return badInput("intervals and retention cannot be negative")
	}
	g.PublishURL = strings.TrimRight(strings.TrimSpace(g.PublishURL), "/")
	if g.Sender.Mode == "" {
		g.Sender.Mode = "hidden"
	}
	if err := store.PutSetting(ctx, s.Pool, settingGeneral, g, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.general = &g
	s.mu.Unlock()
	store.Audit(ctx, s.Pool, actor, "settings.general", "settings", "", "general", store.ResultOK, map[string]any{
		"reconcile_mode": g.ReconcileMode, "reconcile_interval_minutes": g.ReconcileIntervalMinutes,
		"audit_retention_days": g.AuditRetentionDays, "audit_store_content": g.AuditStoreContent, "sender_mode": g.Sender.Mode,
	})
	return nil
}

// Kick wakes the retry worker.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}
