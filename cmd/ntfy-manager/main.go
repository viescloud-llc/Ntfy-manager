// Command ntfy-manager runs the admin UI/API and the publish endpoint.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // time-window rules need timezone data even in a minimal image

	"ntfy-manager/internal/api"
	"ntfy-manager/internal/config"
	"ntfy-manager/internal/db"
	"ntfy-manager/internal/manager"
	"ntfy-manager/internal/publish"
	"ntfy-manager/internal/secret"
	"ntfy-manager/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "rotate-secret":
			if err := rotateSecret(); err != nil {
				log.Fatalf("rotate-secret: %v", err)
			}
			return
		case "version":
			fmt.Println(version)
			return
		case "serve":
		default:
			log.Fatalf("unknown command %q (commands: serve, rotate-secret, version)", os.Args[1])
		}
	}
	if err := serve(); err != nil {
		log.Fatal(err)
	}
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	box, err := secret.New(cfg.AppSecret)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	mgr := manager.New(pool, box)
	if err := mgr.CheckSecret(ctx); err != nil {
		return err
	}
	go mgr.Run(ctx)

	adminAPI := &api.Server{Pool: pool, Mgr: mgr, Box: box, TrustProxy: cfg.TrustProxy, Version: version, UI: web.Dist()}
	admin := &http.Server{Addr: cfg.AdminAddr, Handler: adminAPI.Handler(), ReadHeaderTimeout: 10 * time.Second}
	pub := &http.Server{Addr: cfg.PublishAddr, Handler: publish.NewHandler(pool, mgr, cfg.MaxBodyBytes, cfg.TrustProxy),
		ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 2)
	for name, srv := range map[string]*http.Server{"admin": admin, "publish": pub} {
		go func() {
			log.Printf("%s listening on %s", name, srv.Addr)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("%s server: %w", name, err)
			}
		}()
	}
	log.Printf("ntfy-manager %s started", version)

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	log.Printf("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = admin.Shutdown(shutdownCtx)
	_ = pub.Shutdown(shutdownCtx)
	return nil
}

// rotateSecret re-encrypts everything stored under APP_SECRET with NEW_APP_SECRET, in one
// transaction. Run it while the app is stopped, then start the app with the new secret.
func rotateSecret() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	oldBox, err := secret.New(cfg.AppSecret)
	if err != nil {
		return err
	}
	newBox, err := secret.New(os.Getenv("NEW_APP_SECRET"))
	if err != nil {
		return fmt.Errorf("NEW_APP_SECRET: %w", err)
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	type row struct {
		key  string
		data []byte
	}
	reencrypt := func(selectSQL, updateSQL string) (int, error) {
		rows, err := tx.Query(ctx, selectSQL)
		if err != nil {
			return 0, err
		}
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.key, &r.data); err != nil {
				rows.Close()
				return 0, err
			}
			all = append(all, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, r := range all {
			plain, err := oldBox.Open(r.data)
			if err != nil {
				return 0, fmt.Errorf("%s: %w (is APP_SECRET the current secret?)", r.key, err)
			}
			enc, err := newBox.Seal(plain)
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(ctx, updateSQL, r.key, enc); err != nil {
				return 0, err
			}
		}
		return len(all), nil
	}
	settings, err := reencrypt("SELECT key, secret FROM settings WHERE secret IS NOT NULL",
		"UPDATE settings SET secret = $2, updated_at = now() WHERE key = $1")
	if err != nil {
		return err
	}
	users, err := reencrypt("SELECT id::text, mgmt_token FROM users WHERE mgmt_token IS NOT NULL",
		"UPDATE users SET mgmt_token = $2 WHERE id = $1::uuid")
	if err != nil {
		return err
	}
	// Sessions are keyed with the old secret and cannot be carried over.
	if _, err := tx.Exec(ctx, "DELETE FROM sessions"); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	log.Printf("re-encrypted %d settings and %d user tokens. Start the app with APP_SECRET set to the new secret; admins must log in again.", settings, users)
	return nil
}
