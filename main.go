package main

import (
	"log/slog"
	"net/http"
	"os"
	"strconv"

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
	provider := domeneshopProvider.NewProvider(apiToken, apiSecret)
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
