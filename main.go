package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	domeneshop "github.com/vidarno/external-dns-domeneshop-webhook/internal/client"
	"github.com/vidarno/external-dns-domeneshop-webhook/internal/logging"
	domeneshopProvider "github.com/vidarno/external-dns-domeneshop-webhook/internal/provider"
	webhookpkg "github.com/vidarno/external-dns-domeneshop-webhook/pkg/webhook"
)

func main() {
	// LOG_LEVEL: debug, info (default), warn, error. LOG_FORMAT: text (default) or json.
	logger, err := logging.New(os.Stderr, os.Getenv("LOG_LEVEL"), os.Getenv("LOG_FORMAT"))
	if err != nil {
		slog.Error("invalid logging configuration", "error", err)
		os.Exit(1)
	}
	slog.SetDefault(logger)

	apiToken := os.Getenv("TOKEN")
	apiSecret := os.Getenv("SECRET")

	// DRY_RUN=true: log the changes external-dns asks for, but change nothing at Domeneshop.
	dryRun := false
	if v := os.Getenv("DRY_RUN"); v != "" {
		dryRun, err = strconv.ParseBool(v)
		if err != nil {
			slog.Error("invalid DRY_RUN, use true or false", "value", v)
			os.Exit(1)
		}
	}
	// DOMAIN_CACHE_TTL: how long the Domeneshop domain list is cached, in seconds or as a
	// duration such as "30m". Default 3600 (1h). 0 disables the cache, which makes the
	// webhook call the API far more often and can get your API token blocked.
	domainCacheTTL, err := parseCacheTTL(os.Getenv("DOMAIN_CACHE_TTL"), domeneshop.DefaultDomainCacheTTL)
	if err != nil {
		slog.Error("invalid DOMAIN_CACHE_TTL", "error", err)
		os.Exit(1)
	}
	if domainCacheTTL == 0 {
		slog.Warn("DOMAIN_CACHE_TTL is 0, the domain list is fetched on every lookup; this can get the API token blocked")
	}
	provider := domeneshopProvider.NewProvider(apiToken, apiSecret)
	provider.SetDomainCacheTTL(domainCacheTTL)
	provider.SetDryRun(dryRun)
	if dryRun {
		slog.Warn("dry run mode: record changes are only logged, never applied")
	}

	webhook := webhookpkg.NewWithProvider(provider)

	// Main server for the webhook
	mainMux := http.NewServeMux()
	mainMux.HandleFunc("/", webhook.DomainFilter)
	mainMux.HandleFunc("/records", webhook.Records)
	mainMux.HandleFunc("/adjustendpoints", webhook.AdjustEndpoints)

	// Health check server (not request-logged, to keep probe noise out of the log)
	healthMux := http.NewServeMux()
	healthMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	// Start the main server on port 8888
	go func() {
		slog.Info("webhook server listening", "addr", "localhost:8888")
		err := http.ListenAndServe("localhost:8888", webhookpkg.WithRequestLogging(mainMux))
		slog.Error("webhook server stopped", "error", err)
		os.Exit(1)
	}()

	// Start the health check server on port 8080
	slog.Info("health check server listening", "addr", ":8080")
	err = http.ListenAndServe(":8080", healthMux)
	slog.Error("health check server stopped", "error", err)
	os.Exit(1)
}

// parseCacheTTL reads a cache TTL given as whole seconds ("3600") or a Go
// duration ("1h"). An empty value gives def.
func parseCacheTTL(v string, def time.Duration) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		secs, serr := strconv.Atoi(v)
		if serr != nil {
			return 0, fmt.Errorf("%q is neither whole seconds nor a duration like 30m", v)
		}
		d = time.Duration(secs) * time.Second
	}
	if d < 0 {
		return 0, fmt.Errorf("%q is negative", v)
	}
	return d, nil
}
