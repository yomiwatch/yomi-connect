// Command yomi-connect runs the Yomi pairing service.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("stopped with error", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	var provider dns.Provider
	if cfg.DNS == "cloudflare" {
		provider = dns.NewCloudflare(cfg.CloudflareToken, cfg.CloudflareZoneID, "")
	} else {
		provider = dns.NewMemory()
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()

	handler := api.New(api.Config{
		Zone:           cfg.Zone,
		TMDBKey:        cfg.TMDBKey,
		AllowedOrigins: cfg.Origins,
		TrustedProxies: cfg.TrustedProxies,
	}, st, provider, pairing.New(time.Now))

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Do not log secrets: only whether a token/TMDB key is set.
	log.Info("yomi-connect start",
		"addr", cfg.Addr, "db", cfg.DB, "zone", cfg.Zone, "dns", cfg.DNS,
		"origins", cfg.Origins, "trustedProxies", cfg.TrustedProxies,
		"tmdbKeySet", cfg.TMDBKey != "")

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
