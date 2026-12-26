# ADR 0001: Go for webhook ingestion

- Status: Accepted; implemented for Stripe with the limitations recorded below
- Implementation reviewed: 2026-12-26
- Source revision: `4a66289270d9f0e7d1b36af62ca41543d935d7b5`

## Context

RelayForge (currently named Accord in the repository and Go module) receives provider webhooks delivered at least once. Providers can retry requests, deliver duplicates, and become unavailable. Ingestion needs a small, observable boundary that verifies requests and persists delivery evidence before acknowledging receipt.

Receiving an authentic event does not establish that its business operation has completed. Payment, shipment, banking, reconciliation, and retry workflows belong to the Python integration services. Keeping those responsibilities outside the HTTP request allows ingestion and business processing to evolve independently.

This record describes the checked-in gateway, not the full target architecture.

## Decision

Use a dedicated Go webhook gateway built on `net/http`. Its current responsibility is to receive Stripe requests, verify their signatures through the official Stripe SDK, persist receipts or rejection evidence in PostgreSQL through GORM, and return the ingestion result.

Go supports a focused HTTP service with explicit error handling and request contexts, while developing idiomatic Go is a project learning objective. The standard library router is sufficient for the current routes; another HTTP framework or service is unnecessary.

Inject `WebhookVerifier`, `WebhookReceiptRepository`, and `WebhookRejectionRepository` into `StripeHandler`. These interfaces separate HTTP handling, provider verification, and persistence and support isolated handler tests. Only Stripe has a wired verifier and webhook route. Provider enum values for Shippo, Zendesk, and Plaid do not constitute implemented integrations.

The gateway does not currently execute business operations, call the Python services, publish messages, or write an integration event/outbox record. A successful response acknowledges a stored receipt, not completed downstream work.

## Implemented request flow

1. Serve `POST /v1/stripe` on port `8080` using `http.ServeMux`. The handler also rejects non-POST methods when invoked directly.
2. Capture the local receipt time and generate a new UUID correlation ID for this delivery. Incoming correlation headers are not propagated.
3. Read the original request body through `http.MaxBytesReader`. Startup configures a 2 MiB limit (`2 << 20`); the handler constructor defaults to 1 MiB when given a non-positive limit.
4. Verify the original bytes and `Stripe-Signature` using `stripe-go/v87/webhook.ConstructEventWithOptions` and `STRIPE_ENDPOINT_SECRET`. API-version mismatch checking is explicitly disabled; timestamp tolerance is left to the SDK default. There is no separate content-type check or application payload-schema validation.
5. Build a receipt containing a new internal UUID, the handler correlation ID, integer provider value, provider event ID, event type, payload, SHA-256 payload hash, local receipt time, provider creation time converted from Unix seconds to UTC, status, and duplicate flag.
6. Persist the receipt within a database transaction. Return success only after `RecordEvent` succeeds.

The verifier also generates a correlation UUID, but the persisted receipt and response use the handler's UUID. `NewWebhookReceipt` currently ignores its supplied status argument and initializes new receipts to `PENDING - NEW`, even though the handler passes `ACCEPTED`.

The verifier preserves the original bytes in memory and hashes those bytes. PostgreSQL stores the accepted payload as JSONB; it does not preserve its original whitespace or key ordering. The hash therefore identifies the received bytes, not a later JSONB serialization.

## Delivery history and duplicate detection

`RecordEvent` queries for an existing receipt with the same `(provider, provider_event_id)` using `SELECT ... FOR UPDATE` inside a transaction. If it finds one, it marks the new receipt `IsDuplicate = true` and `Status = DUPLICATE`. It then inserts a new row for the delivery in either case.

This preserves delivery history: recognized duplicates still receive their own receipt UUID and a successful response. The payload hash is stored as evidence, not used as a deduplication key. The checked-in migration provides a non-unique provider-event-ID index and no unique constraint on the provider/event pair.

**This is duplicate marking, not a concurrency-safe idempotency guarantee.** When the event has no existing row, concurrent transactions can both find nothing and insert unmarked receipts; a row lock cannot lock an absent row. No gateway business operation exists to deduplicate yet, and downstream workers must not treat this flag as an exactly-once processing guarantee.

The follow-up idempotency design belongs in [ADR 0005](0005-idempotency-strategy.md). Preserve per-delivery receipts while establishing a separate atomic claim or processing identity for business effects.

## Rejection evidence

Oversized bodies and verification failures are captured separately in `webhook_rejections`. Records include UUIDs, provider, receipt time, reason, request path, all request headers, source IP, details, captured bytes when retained, and a SHA-256 hash of the bytes available to the handler.

- Verification failures are classified as `NO_SIGNATURE` only when the verifier returns its missing-signature sentinel; other verification errors become `BAD_SIGNATURE`.
- Oversized requests use `OVERSIZED_PAYLOAD`.
- `REJECTED_BYTES_STORAGE_LIMIT` defaults to 16 KiB when invalid or non-positive. It is read during package initialization, before `main` loads its dotenv file.
- Bodies above the rejection retention limit are discarded entirely, rather than keeping a prefix. `IsPayloadTruncated` currently remains false even when bytes are discarded.
- For an oversized request, the body and hash cover only the bytes read up to the HTTP limit, not the complete incoming payload.
- `USING_PROXY` enables taking the first `X-Forwarded-For` address. This assumes a trusted proxy has validated that header; otherwise the direct peer address is used. IP parsing failures fall back to `0.0.0.0`.

Ordinary body-read failures return 400 without a rejection row. Rejection persistence is attempted for the paths above but is not guaranteed when capture or storage fails.

## HTTP contract

| Condition | Response |
| --- | --- |
| Verified receipt committed, including a recognized duplicate | `202 Accepted`, JSON receipt metadata |
| Non-POST method on the webhook endpoint | `405 Method Not Allowed` |
| Body read failure other than the size limit | `400 Bad Request` |
| Body exceeds the limit | `413 Request Entity Too Large` |
| Verification failure | `401 Unauthorized` |
| Receipt or rejection write reports classified PostgreSQL unavailability | `503 Service Unavailable` |
| Other receipt persistence failure | `500 Internal Server Error` |

A rejection-capture failure retains 401 or 413. An unclassified rejection-write failure is logged and also retains the original rejection response.

The 202 response serializes the existing Go field names: `AccordID`, `CorrelationID`, `RecordedAt`, `RecievedAt` (current spelling), and `IsDuplicate`. `RecordedAt` is generated while building the response after persistence; it is not a database commit timestamp.

Database-unavailability classification covers PostgreSQL connection exceptions, too many connections, shutdown/unavailability SQL states, network errors, bad connections, and EOF errors. Request cancellation and deadline expiration are explicitly excluded from that classification.

## Startup and observability

Startup currently requires loading `/workspaces/accord/.env`; a missing file exits the process despite the source comment about environment-only production configuration. It checks that `STRIPE_ENDPOINT_SECRET` and `DATABASE_DSN` exist and opens separate GORM connections for receipt and rejection repositories. The gateway does not run schema migrations.

Application logging uses JSON `slog` handlers. Repository success logs include provider and correlation identifiers; receipt logs also include provider event ID and duplicate status. Provider values are stored as integers and rendered as lowercase names through `Provider.LogValue`.

Structured logging is incomplete: correlation keys vary between `correlationID` and `correlation_id`, some verification logs omit correlation, GORM and startup use text logs, and the verifier prints the signature directly to stdout.

`GET /v1/health` always returns 200 with `status: healthy`, `gateway: OK`, and `db`/`workers` set to `Not Implemented`. It is a process-level response, not database readiness. The gateway has no configured HTTP server timeouts, graceful shutdown, metrics endpoint, or distributed tracing.

## Consequences and follow-up

The gateway establishes a narrow ingestion boundary, persists accepted deliveries before acknowledgment, records rejection evidence, and provides testable interfaces. Keeping business workflows in Python remains the architectural direction; their execution and handoff are not implemented by this gateway.

The implementation still needs:

- Atomic processing idempotency without losing delivery history, documented in ADR 0005.
- A durable downstream handoff, coordinated with [ADR 0004](0004-transactional-outbox.md) and [ADR 0007](0007-deferred-message-broker.md).
- Database readiness, bounded HTTP timeouts, graceful shutdown, and metrics.
- Consistent correlation propagation and removal of signature debug output.
- Correct missing-signature classification: the current verifier checks for a single space instead of an empty or absent header, so a genuinely missing header normally becomes `BAD_SIGNATURE`.
- Explicit rejection retention/redaction and proxy trust handling; all headers are currently stored without redaction.
- Alignment of receipt status definitions across languages: Go writes `PENDING - NEW`, which the Python `ReceiptStatus` enum does not currently declare.
- Environment-only startup support and configuration loading before rejection retention settings are initialized.

These are implementation gaps, not guarantees conferred by accepting this ADR.

## Implementation references and validation

Paths are relative to this ADR:

- [Startup and routes](../../services/webhook-gateway/cmd/gateway/main.go)
- [HTTP handler and response mapping](../../services/webhook-gateway/internal/http/webhooks/handlers.go)
- [Verifier and repository interfaces](../../services/webhook-gateway/internal/signatures/verification.go)
- [Stripe verification](../../services/webhook-gateway/internal/signatures/providers/stripe/verification.go)
- [Receipt and response models](../../services/webhook-gateway/internal/signatures/receipts.go)
- [Rejection model and metadata](../../services/webhook-gateway/internal/signatures/rejections.go)
- [Stripe rejection capture](../../services/webhook-gateway/internal/signatures/providers/stripe/rejections.go)
- [Client IP extraction](../../services/webhook-gateway/internal/signatures/client_ip.go)
- [Persistence and database error classification](../../services/webhook-gateway/internal/journal/db.go)
- [Health endpoint](../../services/webhook-gateway/internal/http/utility/status.go)
- [Python schema](../../database/postgresql/schemas/models.py)
- [Checked-in schema migration](../../database/postgresql/alembic/versions/2026_11_16_0830-b5abf4ebec1d_removes_unique_cinstraint_fron_payload_.py)

Existing [handler tests](../../services/webhook-gateway/internal/http/webhooks/handlers_test.go) cover method rejection, size boundaries, successful persistence through a mock repository, missing-signature handling through a mock verifier, generic storage failure, body-read failure, and rejection-capture failure. [Verifier tests](../../services/webhook-gateway/internal/signatures/providers/stripe/stripe_test.go) cover valid signatures, wrong secrets, absent signatures, tampered bodies, expired signatures, and payload hashing.

Those tests do not establish real PostgreSQL transaction behavior, concurrent duplicate detection, or the classified 503 paths. This documentation update was validated against source and relative links; runtime tests were not run.
