// Command server boots the new-energy export coordination service: it wires
// the config, store, notifier, application service, scheduler and HTTP API
// together and listens on the configured port.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"newenergy-port/internal/app"
	"newenergy-port/internal/config"
	"newenergy-port/internal/httpapi"
	"newenergy-port/internal/notify"
	"newenergy-port/internal/scheduler"
	"newenergy-port/internal/store"
)

func main() {
	cfg := config.Default()

	st := store.New(store.Params{
		LockWindow:            cfg.LockWindow,
		DepositWindow:         cfg.DepositWindow,
		MaxContainersPerOwner: cfg.MaxContainersPerOwner,
		DeclarationLeadTime:   cfg.DeclarationLeadTime,
	})
	notifier := notify.NewRecordingNotifier()
	svc := app.NewService(st, notifier, app.SystemClock{}, cfg)
	sched := scheduler.New(svc, cfg.SchedulerInterval)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := sched.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("scheduler stopped: %v", err)
		}
	}()

	router := httpapi.NewRouter(httpapi.NewHandler(svc))
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("new-energy export service listening on %s", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sched.Stop()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
	_ = os.Stdout.Sync()
}
