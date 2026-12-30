# AO-720 adaptive collision radar

[Walkthrough Step 3 and measurement recipes B and D](../../agentic-devops/design/AO-746/README.md)
define the behavior and lab targets for this slice.

## Implementation

1. Add failing coverage for a warmed project with live and inactive worktrees.
   Exercise a post-scan unstaged edit under continuing live work, a fresh explicit
   read, degraded watch coverage, and unresolved liveness. Keep regression
   coverage for sustained live activity and the independent cold deadline.
2. Use the indexed nonterminated session read for background topology. Reuse
   lifecycle evidence of stopped or released runtimes and treat uncertain
   evidence as active for scheduling. Keep per-root scan state in the project
   worker and invalidate it when workspace identity or comparison bases change.
3. Reuse successful background manifests between scans. Keep the 30-second
   poll for live or uncertain roots and the 15-second metadata coalescing window.
   Invalidate roots on metadata signals, widening when the watcher cannot
   attribute a signal. Failed coverage stays on the fast cadence. Schedule cold
   work on an independent deadline with headroom to start every eligible scan
   within five minutes in the lab. Keep unsuccessful scans eligible for retry.
4. Feed the combined observations into the existing overlap and directed notice
   reconciliation. Explicit overlap reads continue to refresh workspace data.
   Record Git commands by pass and root and measure scan and delivery separately.

## Verification

Run focused radar and watcher tests, then the affected Go build, vet, lint, and
race suites. Smoke daemon health and readiness in disposable data and run
directories. Compare matching base and branch lab runs with at least 80 open
worktrees and at most two live agents. Count commands in a warmed fast-pass
minute and report separate cold scan start, completion and delivery timing.
Timestamp the live/live edit and both deliveries on each build. Confirm the
unstaged post-scan edit, degraded coverage, unknown liveness and explicit read.
Remove disposable fixtures and verify CI against the exact PR head.
