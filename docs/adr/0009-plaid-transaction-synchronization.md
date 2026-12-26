# ADR 0009: Reliable Plaid Transaction Synchronization

- **Status:** Proposed
- **Date:** 2026-12-26
- **Scope:** Plaid adapter, Python integration worker, Go webhook gateway, PostgreSQL
- **Related ADRs:** [0001 — Go webhook ingestion](0001-go-webhook-ingestion.md), [0002 — PostgreSQL source of truth](0002-postgresql-source-of-truth.md), [0004 — Transactional outbox](0004-transactional-outbox.md), [0005 — Idempotency strategy](0005-idempotency-strategy.md), [0006 — Reconciliation strategy](0006-reconciliation-strategy.md), [0007 — Deferred message broker](0007-deferred-message-broker.md)

## Context

Plaid provides an incremental view of transactions associated with an Item (a permissioned connection to a financial institution). An Item can contain multiple accounts. Updates are obtained from `POST /transactions/sync`, which returns added, modified and removed transactions, an opaque next cursor, and a pagination indicator.

Plaid's transaction data can change while pages are being retrieved. Notifications can be repeated, delayed or delivered while a previous synchronization is running. A pending transaction may be removed and replaced with a different posted transaction. A posted transaction may also change.

Accord must converge toward Plaid's available transaction state without skipping changes, double-counting transactions, losing notifications or allowing concurrent workers to overwrite each other's checkpoints. Synchronization is not a guarantee that Plaid has already observed every transaction at the financial institution; reconciliation must account for provider data freshness.

The existing architecture favors PostgreSQL as the source of truth, Go for webhook ingestion, and Python for integration orchestration. No new infrastructure dependency is justified for this milestone.

## Decision

Adopt **Item-scoped, notification-driven incremental synchronization**, with durable version counters, session-level PostgreSQL advisory locks, idempotent transaction persistence, and atomic checkpoint commits.

### 1. Integration boundaries

| Component | Responsibility |
| --- | --- |
| Go webhook gateway | Verify Plaid notifications, assign/propagate correlation IDs, durably record accepted receipts and acknowledge receipt. |
| Python event processor | Interpret verified receipts; resolve the Item and durably register a synchronization request. |
| Plaid client/adapter | Authenticate API requests, validate and map responses, normalize provider data and classify provider errors. |
| Python transaction sync service | Coordinate locking, pagination, retries, normalization and checkpoint commits. |
| PostgreSQL repositories | Persist provider connections, accounts, transaction changes, request/completion versions and synchronization run information. |
| Reconciliation service (later) | Use posted bank transactions to evaluate Stripe payouts; reevaluate affected results when data changes. |

The adapter does not own the database transaction, lock lifecycle, retry scheduling or Stripe-specific reconciliation rules. Go does not execute Plaid synchronization.

The first release will use an initial operator- or onboarding-triggered sync, followed by verified `SYNC_UPDATES_AVAILABLE` notifications and periodic work discovery. Call `/transactions/sync` at least once for a new Item to initialize these notifications. Ordinary synchronization retrieves data already made available by Plaid; it does not require `/transactions/refresh`. An optional on-demand refresh or scheduled catch-up request can be added separately to recover from missed provider notifications.

### 2. Item-level cursor and data model

Maintain one synchronization stream per Item, across its permitted accounts. Do not filter by account ID for this initial design. Persist Plaid's cursor verbatim; it is neither a timestamp nor a transaction identifier.

Proposed logical connection fields (names and migration details are subject to implementation review):

| Field | Purpose |
| --- | --- |
| canonical connection ID | Platform-owned stable identity (e.g. UUID). |
| provider + environment + provider Item ID | Unique external connection reference. |
| access token (protected) | Item-scoped Plaid authorization; never log it. |
| advisory_lock_key (BIGINT) | Database-generated, unique, stable identifier in the reserved synchronization lock namespace. |
| sync_cursor (nullable text) | Last successful durable checkpoint; null or initially empty means initial sync. |
| sync_requested_version (BIGINT, default 0) | Monotonic generation of durable synchronization requests. |
| sync_completed_version (BIGINT, default 0) | Highest captured request generation successfully processed. |
| last_successful_sync_at | Local synchronization freshness; distinct from Plaid's last institution update. |

Enforce nonnegative version counters and `sync_completed_version <= sync_requested_version`. Keep one canonical provider connection per external Item/environment. Reserve the lock identifier namespace centrally so no unrelated operation uses the same keys accidentally. Do not use Python's process-dependent `hash()` for the lock key. Stable hashing is an alternative if a dedicated sequence cannot be used, but introduces collision risk.

Accounts and financial transactions have their own canonical IDs and unique provider references. Scope external transaction uniqueness to the provider connection/environment and provider transaction ID (and retain the account reference). Account metadata must exist before dependent transactions are committed, or be upserted in the same unit where appropriate.

### 3. Mutual exclusion using session-level advisory locks

Use an exclusive, non-blocking PostgreSQL session-level advisory lock for each Item. For a single synchronization run:

1. Check out and exclusively reserve one physical PostgreSQL session. Do not share it with another job.
2. Attempt `SELECT pg_try_advisory_lock(:lock_key)`.
3. If acquisition returns false, defer the job; the outstanding requested version remains durable.
4. If acquisition succeeds, read the current cursor and requested/completed versions using that session.
5. End the read transaction before issuing external API calls. Keep the session reserved, but do not hold an open SQL transaction across network requests.
6. Complete the fetch and commit the changes using the same lock-owning session.
7. Release the lock exactly once in a finally/cleanup path using `SELECT pg_advisory_unlock(:lock_key)`; return the connection to the pool only after successful cleanup.

Session-level locks survive a database transaction commit or rollback and are released when PostgreSQL ends the session. Reacquisition by the same session is reentrant and would require balanced releases, so the lock helper must acquire once per ownership scope. Other Items can synchronize concurrently.

**Connection safety:** the database session, not the Python task, owns the lock. If that session disconnects or is invalidated, abandon the run and discard its in-memory batch. Do not reconnect and continue committing as though the lock were still held. If cleanup fails or ownership is uncertain, invalidate/close the physical connection instead of returning it to the pool. Transaction-mode poolers are incompatible with this lock lifecycle; use a direct or session-affine connection. Bound concurrency and API timeouts to avoid exhausting the database pool or indefinitely holding a session.

The lock is cooperative: every path that advances a Plaid Item checkpoint or writes synchronized Item state must follow this convention. As a defensive check, validate the starting checkpoint and captured completion state in the final write transaction; if they no longer match, roll back and restart.

### 4. Pagination and atomic checkpoint persistence

Distinguish the cursor roles:

- **Original cursor:** the committed checkpoint read at the beginning of this batch.
- **Working cursor:** the latest `next_cursor` used for the next page, held only in memory.
- **Final cursor:** the last returned checkpoint after `has_more = false`.

Fetch the complete update using `/transactions/sync`. Collect and validate all pages before writing active transaction state. If Plaid reports `TRANSACTIONS_SYNC_MUTATION_DURING_PAGINATION`, discard the incomplete batch and restart at the original cursor; do not resume from the failed page. Other failed pagination attempts also restart from the committed cursor under the retry policy.

An initial successful response with empty arrays and an empty cursor may mean initialization is still in progress. Do not interpret it as proof that the Item has no transaction history; retain the initialization/freshness state and arrange a later sync. A successfully retrieved empty delta with a valid final cursor is otherwise a normal synchronization outcome.

After the complete batch is fetched and normalized, begin a short PostgreSQL transaction on the reserved session:

1. Upsert added transactions.
2. Apply modified transactions idempotently.
3. Mark removed transactions inactive (soft-delete/tombstone), excluding them from active financial totals. Handle replayed or previously unseen removals safely.
4. Persist the final cursor and the worker's captured target request version.
5. Persist the successful run/checkpoint metadata and, when implemented, any required outbox notifications for reconciliation.
6. Commit.

The transaction changes, cursor and completion version form one atomic unit. Never persist an intermediate page cursor as the durable checkpoint. A failed database transaction leaves the previous committed checkpoint intact so the batch can be retrieved again. If commit acknowledgment is lost, inspect durable state after reacquiring the lock before deciding whether to retry.

When a pending transaction posts, treat the incoming posted record as a distinct provider transaction and the removed pending record as inactive. Preserve the optional pending-transaction reference for auditability. The two changes can span pages, so their visibility should change together in the final commit. A posted transaction is eligible for reconciliation but is not immutable.

### 5. Durable version-based request tracking

A Boolean flag that a worker clears on completion can lose notifications arriving during a running sync. Two monotonic counters avoid this lost-wakeup race.

When a verified receipt becomes a synchronization request, increment `sync_requested_version` atomically:

```sql
UPDATE provider_connections
SET sync_requested_version = sync_requested_version + 1
WHERE id = :connection_id;
```

Mark the receipt/event processed in the same PostgreSQL transaction as registering the request, so a crash cannot acknowledge work without leaving durable pending state. Use the internal receipt identity to avoid reprocessing the same journal row; do not permanently deduplicate Plaid notices solely by identical payload hashes.

Once a worker owns the Item lock, capture `target_version = sync_requested_version`. After applying the complete batch, advance only the completion version corresponding to this captured target. Never copy the current requested version at commit time.

Example:

| Event | Requested | Completed | Worker target |
| --- | ---: | ---: | ---: |
| First notification | 1 | 0 | — |
| Worker starts | 1 | 0 | 1 |
| Second notification arrives during fetch | 2 | 0 | 1 |
| Worker commits first batch | 2 | 1 | 1 |
| Follow-up sync starts | 2 | 1 | 2 |
| Worker commits follow-up batch | 2 | 2 | 2 |

Pending work is identified by:

```sql
SELECT id
FROM provider_connections
WHERE sync_requested_version > sync_completed_version;
```

The worker must refresh its view of outstanding requests after committing. It may run another bounded batch or release the lock and let the durable work scanner schedule another run. The scanner must query pending versions independently of webhook arrival and lock release; this covers notifications arriving at the end of a worker's run. Apply retry scheduling and terminal-state handling to avoid busy loops or starvation.

A version is a local request generation, not a count of unique financial transactions, provider changes or mandatory separate HTTP calls. Multiple notifications may be coalesced into one sync batch.

### 6. Failure recovery and observability

| Failure | Expected behavior |
| --- | --- |
| Lock busy | Defer without consuming a worker indefinitely; preserve pending generation. |
| Pagination mutation | Discard all incomplete changes; restart at the original checkpoint with a bounded retry policy. |
| HTTP 429, transient server failure or timeout | Retry with bounded exponential backoff and jitter; honor provider retry instructions where applicable. |
| Invalid authorization / Item requires login | Classify as intervention-required; preserve the cursor and outstanding work, suspend automatic retries as appropriate. |
| Database write fails | Roll back the entire batch and retry from the committed checkpoint. |
| Worker crashes before commit | Session termination releases the advisory lock; the incomplete database transaction rolls back. Durable pending state remains discoverable. |
| Worker loses lock-owning connection | Abort this attempt, reacquire on a fresh session and reread durable state before proceeding. |
| Worker crashes after commit | A later worker observes the committed cursor and completion version; reprocessing remains safe. |
| Notification arrives during synchronization or lock release | Requested generation remains ahead of completed generation; another run is scheduled. |

Record run ID, correlation ID, provider request IDs, connection reference, attempt count, outcome, error code/classification, page count, counts of changes, duration and timestamps. Never log access tokens, secrets, full raw sensitive financial records, or opaque cursor contents. Avoid per-Item labels in Prometheus to limit metric cardinality; use restricted logs/run records for Item-specific diagnostics.

Track sync latency, error/retry rate, lock contention, pending Item count, checkpoint age, successful sync age and reconciliation mismatch rate as appropriate. Monitor connections and advisory locks through PostgreSQL, including `pg_locks`.

## Alternatives considered

| Alternative | Reason not chosen |
| --- | --- |
| Boolean sync-request flag | A completion-time clear can erase an intervening request; a correctly designed alternative would need its own atomic handoff protocol. |
| Blocking advisory lock | Consumes worker capacity while waiting; a non-blocking lock with durable pending work is sufficient. |
| Transaction-level advisory lock or row lock held throughout HTTP calls | Extends database transaction lifetime across remote network operations. |
| Python process-local mutex | Cannot coordinate separate workers/processes or hosts. |
| Redis distributed lock or broker | Adds infrastructure and operational burden without a demonstrated need at this stage. |
| Persisting each page cursor independently | Risks partial visibility and violates the full-page-set restart requirement during mutations unless a more complex staging protocol is built. |
| Entire transaction history on every update | Wastes API/database resources and gives up incremental synchronization. |
| Hard-delete removed records | Reduces auditability and complicates investigation of transaction replacements and reconciliation changes. |

## Consequences

**Benefits**

- Durable checkpoint and transaction data cannot diverge due to partial writes.
- Multiple workers can synchronize different Items concurrently without conflicting on the same Item.
- Notifications remain discoverable across crashes and lock contention.
- Repeated notifications and retry attempts converge on the same current transaction state.
- No additional distributed lock service or message broker is introduced.

**Trade-offs and limitations**

- Reserving a database session during provider calls consumes a pool slot; size and bound worker concurrency.
- Fetching an entire update before committing uses memory proportional to the batch. Reconsider durable staging for exceptionally large updates; do not advance the live cursor prematurely.
- Additional sync calls may be made after coalesced or repeated notifications; this is acceptable for correctness.
- Soft-deleted records require retention policy, access controls and queries that exclude inactive records.
- A catch-up scheduling policy remains necessary to recover missed webhooks or prolonged upstream lag. The precise schedule, timeouts and retry limits will be set during implementation.
- PostgreSQL advisory locks coordinate cooperating clients only; they do not replace transactional integrity or authorization controls.

## Acceptance criteria

- [ ] Initial Sandbox Item sync retrieves and persists accounts/transactions and survives worker restart.
- [ ] A multi-page synchronization advances the durable cursor only after the complete batch commits.
- [ ] Replaying the same batch does not create duplicate active transactions.
- [ ] Modified and removed transactions update the active view and preserve auditability.
- [ ] A pending-to-posted replacement across pages commits as one update.
- [ ] A forced pagination mutation restarts at the original cursor, preserving the durable checkpoint.
- [ ] Simultaneous workers for the same Item cannot commit conflicting sync runs; workers for different Items can progress.
- [ ] A notification during an in-progress sync causes durable follow-up work, even if the second worker cannot acquire the lock.
- [ ] An injected crash before commit leaves the old cursor, old completed version and no partial transaction writes.
- [ ] An injected crash after commit or lost acknowledgment can be recovered by reading committed state.
- [ ] Connection loss during synchronization aborts the run; pooled sessions are released only when lock cleanup is confirmed.
- [ ] Retryable and operator-actionable errors are distinguishable, observable and recoverable.
- [ ] Logs and metrics expose useful troubleshooting information without leaking credentials or sensitive transaction contents.

## References

- [Plaid Transactions API — /transactions/sync](https://plaid.com/docs/api/products/transactions/#transactionssync)
- [Plaid Transaction states](https://plaid.com/docs/transactions/transactions-data/)
- [Plaid Transactions errors](https://plaid.com/docs/errors/transactions/)
- [Plaid Transactions Sync migration guide](https://plaid.com/docs/transactions/sync-migration/)
- [PostgreSQL Explicit locking — Advisory locks](https://www.postgresql.org/docs/current/explicit-locking.html#ADVISORY-LOCKS)
- [PostgreSQL Advisory lock functions](https://www.postgresql.org/docs/current/functions-admin.html#FUNCTIONS-ADVISORY-LOCKS)
