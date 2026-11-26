// Command yomi-connect runs the Yomi pairing service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/yomiwatch/yomi-connect/internal/api"
	"github.com/yomiwatch/yomi-connect/internal/dns"
	"github.com/yomiwatch/yomi-connect/internal/pairing"
	"github.com/yomiwatch/yomi-connect/internal/store"
)

// version is set at build time with -ldflags "-X main.version=<v>".
var version = "dev"

// janitorEvery is how often stale registrations are removed, and
// reverifyEvery how often published public addresses due for their daily
// check are checked again.
const janitorEvery, reverifyEvery = time.Hour, time.Hour

// redactURL returns raw without userinfo (credentials), for logging.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(invalid URL)"
	}
	u.User = nil
	return u.String()
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	if err := run(os.Args[1:], os.Stdout, os.Getenv, log); err != nil {
		log.Error("stopped with error", "error", err.Error())
		os.Exit(1)
	}
}

func newProvider(cfg config, log *slog.Logger) dns.Provider {
	switch cfg.DNS {
	case "cloudflare":
		return dns.NewCloudflare(cfg.CloudflareToken, cfg.CloudflareZoneID, "")
	case "powerdns":
		p := dns.NewPowerDNS(cfg.PowerDNSURL, cfg.PowerDNSAPIKey, cfg.PowerDNSServerID, cfg.Zone)
		p.Logger = log
		return p
	default:
		return dns.NewMemory()
	}
}

func run(args []string, stdout io.Writer, getenv func(string) string, log *slog.Logger) error {
	fs := flag.NewFlagSet("yomi-connect", flag.ContinueOnError)
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(stdout, version)
		return err
	}
	if fs.NArg() > 0 {
		return runCommand(fs.Args(), stdout, getenv, log)
	}
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	provider := newProvider(cfg, log)
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()

	svc := api.New(api.Config{
		Zone:           cfg.Zone,
		TMDBKey:        cfg.TMDBKey,
		AllowedOrigins: cfg.Origins,
		TrustedProxies: cfg.TrustedProxies,
		Version:        version,
		Logger:         log,
	}, st, provider, pairing.New(time.Now))

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           svc,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The janitor and the re-verification stop (and are waited for) before
	// the store is closed.
	jctx, jcancel := context.WithCancel(ctx)
	var background sync.WaitGroup
	background.Go(func() { svc.RunJanitor(jctx, janitorEvery) })
	background.Go(func() { svc.RunReverify(jctx, reverifyEvery) })
	defer func() {
		jcancel()
		background.Wait()
	}()

	// Do not log secrets: only whether a token/TMDB key is set.
	log.Info("yomi-connect start", "version", version,
		"addr", cfg.Addr, "db", cfg.DB, "zone", cfg.Zone, "dns", cfg.DNS,
		"origins", cfg.Origins, "trustedProxies", cfg.TrustedProxies,
		"tmdbKeySet", cfg.TMDBKey != "")
	if cfg.DNS == "powerdns" {
		log.Info("powerdns", "url", redactURL(cfg.PowerDNSURL), "serverId", cfg.PowerDNSServerID)
	}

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
