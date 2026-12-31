package webhooks

import (
	"accord/services/webhook-gateway/internal/journal"
	"accord/services/webhook-gateway/internal/signatures"
	stripeprovider "accord/services/webhook-gateway/internal/signatures/providers/stripe"
	plaidprovider "accord/services/webhook-gateway/internal/signatures/providers/plaid"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)


// Handler Functions
	// START - Stripe

func NewStripeHandler(
	repo signatures.WebhookReceiptRepository,
	rejectionLog signatures.WebhookRejectionRepository,
	verifier signatures.WebhookVerifier,
	maxBodyBytes int64,
	logger *slog.Logger,
) (*StripeHandler, error) {
	if repo == nil {
		return nil, errors.New("repo cannot be of nil value")
	}
	if rejectionLog == nil {
		return nil, errors.New("rejection log cannot be of nil value")
	}
	if verifier == nil {
		return nil, errors.New("verifier cannot be of nil value")
	}
	if maxBodyBytes <= 0 {
		maxBodyBytes = 1 << 20
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &StripeHandler{
		Repo:         repo,
		RejectionLog: rejectionLog,
		Verifier:     verifier,
		MaxBodyBytes: maxBodyBytes,
		Logger:       logger,
		now:          time.Now,
	}, nil
}

type StripeHandler struct {
	Repo         signatures.WebhookReceiptRepository
	RejectionLog signatures.WebhookRejectionRepository
	Verifier     signatures.WebhookVerifier
	MaxBodyBytes int64
	Logger       *slog.Logger
	now          func() time.Time
}
func (sh *StripeHandler) CatchWebhook(
	w http.ResponseWriter,
	r *http.Request,XP
) {
	currentTime := sh.now()
	ctx := r.Context()
	incomingRequestCorrelationID := uuid.New()
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, sh.MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			rejection, err := sh.Verifier.CaptureRejection(
				body,
				*r,
				currentTime,
				ctx,
				incomingRequestCorrelationID,
				signatures.RejectionReasonTypePayloadTooLarge,
				"Incoming Request Body Is Over the Set Threshold.",
			)
			if err != nil {
				sh.Logger.ErrorContext(ctx, "unable to capture rejection", "error", err)
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			rejectionLoggingIssue := sh.RejectionLog.LogRejection(ctx, &rejection)
			if rejectionLoggingIssue != nil {
				sh.Logger.ErrorContext(ctx, "unable to log rejection", "error", rejectionLoggingIssue)
				if errors.Is(rejectionLoggingIssue, journal.ErrPostGresUnavailable) {
					http.Error(w, "Service temporarily unavailable",
						http.StatusServiceUnavailable)
					return
				}

			}
			http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Unable to read request's body", http.StatusBadRequest)
		return

	}

	incomingEvent, err := sh.Verifier.Verify(ctx, r.Header, body)

	if err != nil {
		var rejectionReason signatures.RejectionReasonType
		var rejectionDetails string
		if errors.Is(err, stripeprovider.ErrMissingStripeSignature) {
			sh.Logger.WarnContext(ctx, fmt.Sprintf("warning: incomplete http request recieved: %s", err), "correlationID", incomingRequestCorrelationID)
			rejectionReason = signatures.RejectionReasonTypeMissingSignature
			rejectionDetails = "Incoming Request failed to provide Stripe Signature in HTTP Headers"
		} else {
			sh.Logger.WarnContext(ctx, fmt.Sprintf("warning: unverifiable http request recieved: %s", err), "correlationID", incomingRequestCorrelationID)
			rejectionReason = signatures.RejectionReasonTypeInvaildSignature
			rejectionDetails = "Incoming Request Cannot Be Verifed: Stripe signature verification failed."
		}
		rejection, err := sh.Verifier.CaptureRejection(
			body,
			*r,
			currentTime,
			ctx,
			incomingRequestCorrelationID,
			rejectionReason,
			rejectionDetails,
		)
		if err != nil {
			sh.Logger.ErrorContext(ctx, "unable to capture rejection", "error", err, "correlation_id", incomingRequestCorrelationID)
			w.WriteHeader(http.StatusUnauthorized)
			return

		}
		rejectionLoggingIssue := sh.RejectionLog.LogRejection(ctx, &rejection)
		if rejectionLoggingIssue != nil {
			sh.Logger.ErrorContext(ctx, "unable to log rejection", "error", rejectionLoggingIssue, "correlation_id", incomingRequestCorrelationID)
			if errors.Is(rejectionLoggingIssue, journal.ErrPostGresUnavailable) {
				http.Error(w, "Service temporarily unavailable",
					http.StatusServiceUnavailable)
				return
			}

			w.WriteHeader(http.StatusUnauthorized)
			return

		}
		http.Error(w, "unable to verify webhook authenticity", http.StatusUnauthorized)
		return
	}
	receipt := signatures.NewWebhookReceipt(incomingEvent, signatures.ReceiptStatusAccepted, currentTime, incomingRequestCorrelationID)
	err = sh.Repo.RecordEvent(ctx, &receipt)
	if err != nil {
		sh.Logger.ErrorContext(ctx, fmt.Sprintf("db_write_Unable to record an event to databae: %s", err), "correlationID", incomingRequestCorrelationID)
		if errors.Is(err, journal.ErrPostGresUnavailable) {
			http.Error(w, "Service temporarily unavailable",
				http.StatusServiceUnavailable)
			return
		}

		http.Error(w, "unable catalog event", http.StatusInternalServerError)
		return

	}
	resp := signatures.NewProcessedReciept(receipt)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		sh.Logger.ErrorContext(ctx, fmt.Sprintf("failed to encode Stripe post procerssing responder: %s", err), "correlationID", incomingRequestCorrelationID)
	}
}
	// END - Stripe

	// START - Plaid

func NewPlaidHandler(
	repo signatures.WebhookReceiptRepository,
	rejectionLog signatures.WebhookRejectionRepository,
	verifier signatures.WebhookVerifier,
	maxBodyBytes int64,
	logger *slog.Logger,
) (*PlaidHandler, error) {
	if repo == nil {
		return nil, errors.New("repo cannot be of nil value")
	}
	if rejectionLog == nil {
		return nil, errors.New("rejection log cannot be of nil value")
	}
	if verifier == nil {
		return nil, errors.New("verifier cannot be of nil value")
	}
	if maxBodyBytes <= 0 {
		maxBodyBytes = 1 << 20
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &PlaidHandler{
		Repo:         repo,
		RejectionLog: rejectionLog,
		Verifier:     verifier,
		MaxBodyBytes: maxBodyBytes,
		Logger:       logger,
		now:          time.Now,
	}, nil
}

type PlaidHandler struct {
	Repo         signatures.WebhookReceiptRepository
	RejectionLog signatures.WebhookRejectionRepository
	Verifier     signatures.WebhookVerifier
	MaxBodyBytes int64
	Logger       *slog.Logger
	now          func() time.Time
}
func (ph *PlaidHandler) CatchWebhook(
	w http.ResponseWriter,
	r *http.Request,){

	}
	// END - Plaid
