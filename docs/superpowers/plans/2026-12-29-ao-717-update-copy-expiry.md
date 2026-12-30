# AO-717 Update database copy expiry

Implement the update-copy part of [walkthrough Step 6 and recipes B and E](../../agentic-devops/design/AO-746/README.md#step-6-check-old-data-after-a-week-ao-514-ao-717-ao-716). The seven days begin when the migrated database first serves successfully under a verified daemon build.

## Design

- Keep the pre-migration SQLite backup gate. The copy must succeed before migration runs, including when disk space runs out. Publish new copies without replacing any existing file. Keep the familiar path when it is free and give additional copies distinct names. Report the actual rollback path.
- Record provenance for a newly published copy. Verify a regular, unchanged file in the owned backups directory immediately before removal. Keep existing backups without matching provenance and keep extra copies from previous upgrades and rollbacks. A failed bookkeeping write protects the copy.
- Use the daemon's exclusive data-directory lock and capture the live database identity before SQLite opens. Verify the migrated store and the daemon's own loopback health response before recording the start. Identify the running build with stamped build metadata. Tie the clean-shutdown receipt to a one-use token in the lock file. Acquisition reads the previous token before rewriting the owner PID, so existing daemons that acquire the lock consume it even without a SQLite write. Consume the matching receipt before open. A changed database, another build, an unclean stop, a schema override or missing evidence breaks continuity. A later verified healthy start can begin a new window when copy provenance is intact. Skip expiry where the filesystem cannot supply that evidence.
- Check the cutoff only at verified healthy startup. Remove only the tracked copy when a full seven days have passed and log its bytes. Leave the recovery copy on any uncertainty. Keep tracking outside SQLite so rollback retains the existing backup format.

## Implementation and proof

1. Write failing fixture tests for a healthy first start, the cutoff on both sides, legacy and untracked copies, replacement of a tracked copy, uncertain continuity and rollback followed by a fresh window. Check copy-failure and low-space behavior before any schema change.
2. Implement copy provenance and restart checks, then wire the verifier into the existing daemon readiness and clean-shutdown paths. Run the focused tests and check for regression in migration and startup. Recheck overlapping PR #1011 before integration.
3. Exercise the documented restore in an owned temporary fixture during the protected window. Verify its old artifact layout, restore a fixture conversation with history and search, and confirm repeated import or replay produces no duplicate. Verify the independent eligible fixture removes the copy and logs the recorded byte count. Update the public rollback instructions and the walkthrough measurement recipe.
4. Run the touched-area checks from the repository root, including `npm run verify -- --tests` and `npm run lint`, and the focused SQLite and daemon suites. Run the isolated startup smoke with temporary `AO_DATA_DIR` and `AO_RUN_FILE` and clean up only owned fixtures. Open the draft against `develop`, record proof and request the manager's independent review of the verified head.
