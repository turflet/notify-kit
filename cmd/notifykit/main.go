// Command notifykit runs the central NotifyKit service.
//
//	notifykit serve            run the role from NOTIFYKIT_ROLE (api|worker|all)
//	notifykit migrate          apply migrations (one-off deployment step)
//	notifykit migrate-down N   revert N migrations (development only; drops data)
//	notifykit reencrypt        move provider secrets to NOTIFYKIT_ENCRYPTION_ACTIVE_KEY
//	notifykit gen-key          print a random base64 32-byte key (encryption key / pepper)
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/joho/godotenv"

	"github.com/vishalyadav0987/notifykit"
	"github.com/vishalyadav0987/notifykit/internal/vault"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "notifykit:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if err := godotenv.Load(); err != nil {
		return fmt.Errorf("failed to load .env: %w", err)
	}

	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd == "gen-key" {
		k, err := vault.GenerateKey()
		if err != nil {
			return err
		}
		fmt.Println(k)
		return nil
	}

	closeLog, err := notiflog.Init()
	if err != nil {
		return err
	}
	defer closeLog()

	cfg, err := notifykit.LoadConfig()
	if err != nil {
		return err
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "migrate":
		return notifykit.Migrate(ctx, db)
	case "migrate-down":
		if len(args) < 2 {
			return errors.New("usage: notifykit migrate-down <steps>")
		}
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return notifykit.MigrateDown(ctx, db, n)
	case "reencrypt":
		svc, err := notifykit.New(cfg, db, notifykit.Options{})
		if err != nil {
			return err
		}
		n, err := svc.ReencryptCredentials(ctx)
		fmt.Printf("re-encrypted %d provider configuration(s)\n", n)
		return err
	case "serve":
		return serve(ctx, cfg, db)
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func serve(ctx context.Context, cfg notifykit.Config, db *sql.DB) error {
	svc, err := notifykit.New(cfg, db, notifykit.Options{})
	if err != nil {
		return err
	}

	if cfg.Role != notifykit.RoleAPI {
		if err := svc.StartWorkers(ctx); err != nil {
			return err
		}
	}

	// Workers still expose /healthz and /readyz for orchestration.
	server := &http.Server{
		Addr: cfg.HTTPAddr, Handler: svc.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	errCh := make(chan error, 1)
	go func() {
		notiflog.L().Info("notifykit.listening", "addr", cfg.HTTPAddr, "role", cfg.Role)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}

	notiflog.L().Info("notifykit.shutting_down")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = server.Shutdown(sctx)
	return svc.Shutdown(sctx)
}

func openDB(cfg notifykit.Config) (*sql.DB, error) {
	db, err := sql.Open("pgx", cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(cfg.DBMaxConns)
	db.SetMaxIdleConns(cfg.DBMaxConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return db, nil
}
