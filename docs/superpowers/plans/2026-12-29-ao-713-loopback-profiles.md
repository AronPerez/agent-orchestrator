# AO-713 loopback profiling implementation plan

Implement [walkthrough step 7 and appendix F](../../agentic-devops/design/AO-746/README.md#step-7-ask-why-the-service-is-busy-ao-713). The walkthrough supplies text frames and a lab recipe.

## Listener boundary

Read `AO_PPROF=1` at startup. Mount exact GET routes for `/debug/pprof/profile` and `/debug/pprof/heap` with the Go standard-library handlers on the primary HTTP server. Keep `loopbackHostGuard` outermost and use the existing local-control request predicate. Preserve request IDs and expected-host checks. Send agent-token requests to the shared router so its access policy still handles them. The shared router remains the input to the authenticated LAN and tunnel listeners.

## Implementation and verification

- [ ] Write a listener test in `backend/internal/httpd/server_test.go` that loads the enabled environment and requests a heap profile from the primary server. Confirm it fails with a 404 before editing production code.
- [ ] Test exact path and method routing, local-control Host and Origin checks, expected-host validation, and valid and invalid agent tokens. Test authenticated LAN and tunnel-facing listeners with profiling on and off, using ephemeral ports and disposable credentials.
- [ ] Read the switch in `backend/internal/config/config.go` and mount the handlers in `backend/internal/httpd/server.go`. Run the listener test to green and simplify any duplicated setup. Keep the regression test because an incorrect mount or lost guard could expose process diagnostics.
- [ ] Run the affected package suites, Go workflow checks and CLI E2E checks. Record the platform or dependency requirement for any check that cannot run locally.
- [ ] Build and start an isolated daemon with a temporary data directory and run file. Verify health and readiness and collect a 30-second CPU profile and a heap profile. Parse both with `go tool pprof`. Verify the disabled and authenticated LAN 404 responses. Stop the lab and delete its scratch data. Publish status and parse results only.
- [ ] Request independent review on the ready PR against `develop` and report the exact head, checks and remaining requirements.
