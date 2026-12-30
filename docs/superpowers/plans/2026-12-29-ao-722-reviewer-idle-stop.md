# AO-722 reviewer idle stop implementation plan

Implement the approved [Step 4](../../agentic-devops/design/AO-746/README.md#step-4-finish-a-review-and-start-the-next-one-ao-722) in Go. Use the review reaper's regular sweep, the existing per-worker lock and the typed chat controller gate. Keep the review, verdict, and provider conversation available to the existing trigger restore flow.

## Constraints

- Use 30 minutes after the last matched review run, delivery, or accepted chat work settles. The feature runs independently of worker hibernation and Developer Mode.
- Stop only a confirmed, resumable chat owner. Queued and unsettled work, failed probes, and uncertain ownership keep the reviewer alive. An unsent draft creates no backend work.
- Preserve the startup recovery rules for stopped, live, and in-flight reviewers. Keep the change on the assigned branch against develop.

## Review sweep and chat stop

- [x] RED. Add lifecycle coverage for the first sweep at 30 minutes, the sweep just before it, and matching queued runs and pending deliveries. Add chat tests for accepted and unsettled turns, a mismatched controller generation, provider work and an unconfirmed stop.
- [x] GREEN. Enumerate eligible reviewer candidates on the normal sweep. Under the worker lock, re-read the review and use the existing run matching rules to find whether work remains and when the latest run and delivery settled.
- [x] GREEN. In the typed chat service, hold the owner gate and dispatch lock for the final eligibility check and intake fence. Check durable turn settlement, in-memory work, provider inventory, and persistent controller ownership. Reuse the history-preserving chat shutdown path. Clear only the matching handle after shutdown is confirmed.
- [x] REFACTOR. Reuse existing store reads and owner cleanup where their semantics match. Keep ownership and stop confirmation readable at each boundary. Regenerate SQL bindings for any changed queries.

## Independent review follow-up

- [x] RED. Exercise the exact cutoff through the real reaper with zero active review runs. Hold the handle after a refused shutdown and require the next sweep to retry it. Simulate late host exit and verify the same generation's handle is cleared.
- [x] GREEN. Deliver successful empty reaper passes. Keep the fenced controller registered until the matching host and controller are confirmed stopped, and use the existing host shutdown and gone checks on later sweeps.

## Verification and handoff

- [ ] Run focused tests, the root verification commands for changed files, and the backend lint suite. Keep permanent tests for shutdown, data preservation, and races at the acceptance boundary.
- [x] In owned disposable fixtures, verify the first eligible sweep stops the host and the next trigger restores the same conversation and posts a verdict. Verify queued reviews, unsettled delivery, and accepted chat keep the host alive. Remove only the fixture owner's processes and files.
- [ ] Publish the single draft against develop, claim it, and hand the exact head to the manager for independent review. Record the verification evidence and known limitations before marking it ready.
