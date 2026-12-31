package main

import (
	"accord/services/webhook-gateway/internal/http/utility"
	"accord/services/webhook-gateway/internal/http/webhooks"
	"accord/services/webhook-gateway/internal/journal"
	stripeprovider "accord/services/webhook-gateway/internal/signatures/providers/stripe"
	"fmt"
	"github.com/joho/godotenv"
	"log"
	"log/slog"
	"net/http"
	"os"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)) //

	// Allow production to supply environment variables without a .env file.
	if err := godotenv.Load("/workspaces/accord/.env"); err != nil {
		// This will print the exact reason (e.g., file not found or permission denied)
		logger.Error(fmt.Sprintf("load .env: %v", err))
		os.Exit(1)
	}
	_, StripeEndpointSecretExists := os.LookupEnv("STRIPE_ENDPOINT_SECRET")
	if !StripeEndpointSecretExists {
		logger.Error("REQUIRED ENV VAR `STRIPE_ENDPOINT_SECRET` NOT SET...Exiting...\n ")
		os.Exit(1)

	}
	_, PlaidClientIDExists := os.LookupEnv("PLAID_CLIENT_ID")
	if !PlaidClientIDExists {
		logger.Error("REQUIRED ENV VAR `PLAID_CLIENT_ID` NOT SET...Exiting...\n ")
		os.Exit(1)
	}
		_, PlaidSecretExists := os.LookupEnv("PLAID_SECRET")
	if !PlaidSecretExists {
		logger.Error("REQUIRED ENV VAR `PLAID_SECRET` NOT SET...Exiting...\n ")
		os.Exit(1)
	}
		_, PlaidAPIHostExists := os.LookupEnv("PLAID_API_HOST")
	if !PlaidAPIHostExists {
		logger.Error("REQUIRED ENV VAR `PLAID_API_HOST` NOT SET...Exiting...\n ")
		os.Exit(1)
	}
	_, DatabaseDSNExists := os.LookupEnv("DATABASE_DSN")
	if !DatabaseDSNExists {
		logger.Error("REQUIRED ENV VAR `DATABASE_DSN` NOT SET...Exiting...\n ")
		os.Exit(1)
	}
	RecieptDBConnection, err := journal.NewRepository(os.Getenv("DATABASE_DSN"))
	if err != nil {
		logger.Error(fmt.Sprintf("unable to establish database connection: %v", err))
		os.Exit(1)
	}
	LogDBConnection, err := journal.NewRejectionLog(os.Getenv("DATABASE_DSN"))
	if err != nil {
		logger.Error(fmt.Sprintf("unable to establish database connection: %v", err))
		os.Exit(1)
	}

	// Add "log/slog" and "os" to your imports.
	appLogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(appLogger)

	GatewayMux := http.NewServeMux()
	stripeHandler, err := webhooks.NewStripeHandler(
		RecieptDBConnection,
		LogDBConnection,
		&stripeprovider.StripeVerifier{EndpointSecret: os.Getenv("STRIPE_ENDPOINT_SECRET")},
		2<<20,
		logger,
	)
	if err != nil {
		logger.Error(fmt.Sprintf("unable to create stripe handler: %v", err))
		os.Exit(1)
	}
	GatewayMux.HandleFunc("POST /v1/stripe", stripeHandler.CatchWebhook)
	GatewayMux.HandleFunc("GET /v1/health", utility.StatusHandler)

	log.Println("Server starting on :8080...\n")
	if err := http.ListenAndServe(":8080", GatewayMux); err != nil {
		logger.Error(fmt.Sprintf("Server failed: %v", err))
		os.Exit(1)
	}

}
