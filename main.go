package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"server-cost-analyser/internal/auth"
	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/db"
	"server-cost-analyser/internal/monitor"
	"server-cost-analyser/internal/server"
)

func main() {
	cfg := config.Load()
	modeFlag := flag.String("mode", cfg.Mode, "Run mode: agent or server")
	syncAdmin := flag.Bool("sync-admin", false, "Sync ADMIN_USERNAME and ADMIN_PASSWORD to SQLite and exit")
	flag.Parse()

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("Failed to open SQLite DB (%s): %v", cfg.DBPath, err)
	}
	defer store.Close()

	if *syncAdmin {
		if err := auth.SyncAdminCredentials(store, cfg.AdminUsername, cfg.AdminPassword); err != nil {
			log.Fatalf("Failed to sync admin credentials: %v", err)
		}
		log.Println("Admin credentials synced.")
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if *modeFlag == "agent" {
		log.Printf("Starting Go cost-agent (DB: %s)", cfg.DBPath)
		mon := monitor.New(store)
		mon.Run(ctx)
		log.Println("cost-agent stopped cleanly.")
		return
	}

	if err := auth.SyncAdminCredentials(store, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		log.Printf("[WARN] Admin credential sync failed: %v", err)
	}

	if os.Getenv("START_MONITOR") == "true" {
		mon := monitor.New(store)
		go mon.Run(ctx)
	}

	srv, err := server.New(store, cfg, "templates")
	if err != nil {
		log.Fatalf("Failed to initialize templates/server: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              cfg.Host + ":" + cfg.Port,
		Handler:           srv.Handler("static"),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("Starting Go cost-tracker web/API server on %s:%s", cfg.Host, cfg.Port)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
	log.Println("cost-tracker stopped cleanly.")
}
