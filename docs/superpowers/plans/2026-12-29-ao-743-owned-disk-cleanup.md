# AO-743 owned lab disk cleanup implementation plan

**Goal.** Preview and explicitly reclaim disposable files in one verified, ended lab while retaining readable evidence.

**Spec.** [Step 8 and measurement recipe G](../../agentic-devops/design/AO-746/README.md#step-8-end-the-test-run-and-keep-the-evidence-ao-718-ao-743).

**Architecture.** Extend the macOS Python lab script behind its existing shell entry point. Use the enrollment, teardown result, ownership census and per-lab lock for both commands. Preserve the registered sandbox directories as identity anchors. Keep `daemon.log` and optional QA evidence under `evidence/` outside the disposable directories. Bind the preview to the current registration, exact disposable inventory and evidence checksums.

## Implementation and verification

- [ ] Add tests in `scripts/ao-lab.test.py` for mandatory preview, unchanged inventory, evidence integrity, stale and ambiguous process identities, failed teardown, an intact live peer, unregistered roots, links, path replacement and lock contention. Run the tests before adding the commands and record the expected failure.
- [ ] Add `clean --dry-run <lab>` and `clean <lab>` in `scripts/ao-lab.py`. Require successful teardown and zero live or uncertain processes. Inventory only enrolled disposable paths. Refuse links, foreign devices and unexpected file types. Check evidence readability and SHA-256 before applying and after removal.
- [ ] Serialize cleanup with `end` and cleanup for the same lab. Use directory-relative operations with no symlink following. Revalidate the preview and individual entries, including substitutions during removal. Keep uncertain objects for inspection and require a fresh preview if the inventory changes.
- [ ] Document the commands, evidence location and recovery after a refusal in `scripts/README.md`. Run `bash -n scripts/ao-lab.sh`, `python3 scripts/ao-lab.test.py` and `node scripts/check-doc-links.mjs`.
- [ ] Smoke two isolated services in a fresh temp registry. Capture accounted process counts, inventory and bytes removed, `du -sk` before and after, evidence checksum before and after, and `/usr/bin/time -p` for matched setup. Reap only fixtures created for the test. Use the results for the single draft PR into `develop` and verify hosted checks for its head.
