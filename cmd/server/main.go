package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aetherai/video-service/internal/config"
	"github.com/aetherai/video-service/internal/storage"
	"github.com/aetherai/video-service/internal/upload"
	"github.com/aetherai/video-service/internal/webhook"
	"github.com/aetherai/video-service/internal/worker"
)

func main() {
	cfg := config.Load()

	if err := os.MkdirAll(cfg.ScratchDir, 0o755); err != nil {
		log.Fatalf("scratch dir: %v", err)
	}

	ctx := context.Background()

	gcs, err := storage.NewGCSClient(ctx, cfg)
	if err != nil {
		log.Fatalf("gcs init: %v", err)
	}
	defer gcs.Close()

	wh := webhook.New(cfg)

	pool := worker.NewPool(cfg, gcs, wh)
	pool.Start(ctx)
	defer pool.Stop()

	handler := upload.NewHandler(cfg, pool)

	mux := http.NewServeMux()
	handler.Register(mux)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           withCORS(cfg, mux),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		log.Printf("video service listening on %s (workers=%d, scratch=%s)",
			cfg.ListenAddr, cfg.WorkerCount, cfg.ScratchDir)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
	log.Println("shutting down...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func withCORS(cfg *config.Config, next http.Handler) http.Handler {
	allowAll := len(cfg.AllowedOrigins) == 1 && cfg.AllowedOrigins[0] == "*"
	allowed := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, o := range cfg.AllowedOrigins {
		allowed[o] = true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			} else if allowed[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
