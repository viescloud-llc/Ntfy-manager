// Package config reads the few settings that come from the environment.
// Everything else, including the ntfy connection, is configured in the UI.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	AppSecret string
	// DatabaseURL comes from DATABASE_URL if set, otherwise it is built from the DB_* variables.
	DatabaseURL string
	AdminAddr   string
	PublishAddr string
	// TrustProxy makes the app read the client address from proxy headers.
	TrustProxy bool
	// MaxBodyBytes caps a publish request body (message or attachment).
	MaxBodyBytes int64
}

func Load() (Config, error) {
	c := Config{
		AppSecret:    os.Getenv("APP_SECRET"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		AdminAddr:    env("ADMIN_ADDR", ":8080"),
		PublishAddr:  env("PUBLISH_ADDR", ":8081"),
		TrustProxy:   boolEnv("TRUST_PROXY", false),
		MaxBodyBytes: 20 << 20,
	}
	if c.AppSecret == "" {
		return c, fmt.Errorf("APP_SECRET is required (generate one with: openssl rand -base64 48)")
	}
	if c.DatabaseURL == "" {
		var err error
		if c.DatabaseURL, err = databaseURLFromParts(); err != nil {
			return c, err
		}
	}
	if v := os.Getenv("MAX_BODY_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("MAX_BODY_MB must be a positive number")
		}
		c.MaxBodyBytes = int64(n) << 20
	}
	return c, nil
}

// databaseURLFromParts builds the connection string from the separate DB_* variables.
// Building it here means a password with characters such as @ or / needs no escaping.
func databaseURLFromParts() (string, error) {
	host, password := os.Getenv("DB_HOST"), os.Getenv("DB_PASSWORD")
	if host == "" || password == "" {
		return "", fmt.Errorf("set DB_HOST and DB_PASSWORD (and DB_PORT, DB_USER, DB_NAME, DB_SSLMODE if they differ from the defaults), or set DATABASE_URL")
	}
	port := env("DB_PORT", "5432")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("DB_PORT must be a port number, got %q", port)
	}
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(env("DB_USER", "ntfymgr"), password),
		Host:   net.JoinHostPort(host, port),
		Path:   "/" + env("DB_NAME", "ntfymgr"),
	}
	if mode := os.Getenv("DB_SSLMODE"); mode != "" {
		u.RawQuery = url.Values{"sslmode": {mode}}.Encode()
	}
	return u.String(), nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func boolEnv(key string, fallback bool) bool {
	switch strings.ToLower(os.Getenv(key)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}
