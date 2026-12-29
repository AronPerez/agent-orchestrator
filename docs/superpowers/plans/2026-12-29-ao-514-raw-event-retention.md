# AO-514 Raw provider-event retention

Implements the raw-event part of [walkthrough Step 6 and measurement recipe C](../../agentic-devops/design/AO-746/README.md#step-6-check-old-data-after-a-week-ao-514-ao-717-ao-716).

## Storage contract

- Start from the durable session archive timestamp. Apply a seven-day window and preserve rows whose end time or ownership cannot be established.
- Check session, conversation and branch ownership, open work, review liveness and authentication repair in the same write that clears eligible payloads. Keep live and resumable owners, including hibernated sessions and shared provider history.
- Retain event identities and materialized messages, activities, turns, search and usage. Replace eligible payloads with valid JSON that denotes absence. Historical reprojection of those payloads requires a recovery copy.
- Use bounded primary-key windows so sparse eligibility cannot turn a limited update into a full-table scan. Confirm the SQLite query plan on the migrated fixture before considering an index.
- Run small, cancellable batches from daemon maintenance after startup reconciliation. Save the fixed scan head and each completed window cursor under the daemon data directory so restarts resume the scan and new arrivals cannot delay wraparound. Reuse incremental page reclaim with a fixed budget. Log payload counts and free pages. Check database and WAL file sizes independently in the lab.

## Implementation and verification

1. Add disposable SQLite tests for the cutoff, protected owners, unresolved state and bounded progress. Make them fail before implementing retention.
2. Implement the SQL and store operation, regenerate with `npm run sqlc`, and check the query plan and affected rows. Exercise the archive read and replay identity after pruning.
3. Verify an archived chat can restore through the normal lifecycle with history and search intact and a replayed provider event produces no duplicate. Verify the post-reconciliation maintenance entry point and bounded reclaim.
4. Run the focused suites, current backend workflow commands and isolated daemon readiness smoke. Record exact results and any environment limits. Open the pull request as a draft and hand off independent review after local proof.

A revert stops future pruning. It cannot recover payloads already cleared. Update-copy expiry and host cleanup are separate walkthrough slices.
