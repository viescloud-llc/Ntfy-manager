package config

import (
	"net/url"
	"strings"
	"testing"
)

func setBase(t *testing.T) {
	t.Helper()
	for _, k := range []string{"DATABASE_URL", "DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME", "DB_SSLMODE", "MAX_BODY_MB"} {
		t.Setenv(k, "")
	}
	t.Setenv("APP_SECRET", "0123456789abcdef0123456789abcdef")
}

func TestDatabaseURLFromParts(t *testing.T) {
	setBase(t)
	t.Setenv("DB_HOST", "db.internal")
	t.Setenv("DB_PASSWORD", "p@ss:w/rd?#")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(c.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := u.User.Password(); pw != "p@ss:w/rd?#" || u.User.Username() != "ntfymgr" || u.Host != "db.internal:5432" || u.Path != "/ntfymgr" || u.RawQuery != "" {
		t.Errorf("unexpected URL %q", c.DatabaseURL)
	}

	t.Setenv("DB_PORT", "6543")
	t.Setenv("DB_USER", "svc")
	t.Setenv("DB_NAME", "manager")
	t.Setenv("DB_SSLMODE", "require")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.DatabaseURL, "postgres://svc:") || !strings.HasSuffix(c.DatabaseURL, "@db.internal:6543/manager?sslmode=require") {
		t.Errorf("unexpected URL %q", c.DatabaseURL)
	}
}

func TestDatabaseURLWinsOverParts(t *testing.T) {
	setBase(t)
	t.Setenv("DB_HOST", "ignored")
	t.Setenv("DB_PASSWORD", "ignored")
	t.Setenv("DATABASE_URL", "postgres://a:b@c:5432/d")
	c, err := Load()
	if err != nil || c.DatabaseURL != "postgres://a:b@c:5432/d" {
		t.Errorf("got %q, %v", c.DatabaseURL, err)
	}
}

func TestDatabaseSettingsRequired(t *testing.T) {
	setBase(t)
	if _, err := Load(); err == nil {
		t.Error("missing database settings must be an error")
	}
	t.Setenv("DB_HOST", "db")
	if _, err := Load(); err == nil {
		t.Error("a missing password must be an error")
	}
	t.Setenv("DB_PASSWORD", "x")
	t.Setenv("DB_PORT", "not-a-port")
	if _, err := Load(); err == nil {
		t.Error("a bad port must be an error")
	}
}
