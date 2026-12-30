# AO-718 owned lab teardown

Build the process portion of [Step 8 and measurement recipe G](../../agentic-devops/design/AO-746/README.md#step-8-end-the-test-run-and-keep-the-evidence-ao-718-ao-743).

1. Add a disposable fixture that starts two labs through the script, creates a detached host in each, and checks that ending one leaves the other healthy. Cover unregistered paths, a simulated service path and its alias, and a stale process identity before implementing teardown.
2. Expose `scripts/ao-lab.sh start -- <binary> daemon`, `list`, and `end <lab>`. Create each lab in a private canonical temp directory with its own home, data directory, run file and log. Only the script can enroll a launch. Keep the root and its evidence after teardown.
3. Bind the registration to the machine boot, root directory and OS process identity. On macOS use the kernel's unique process and original parent IDs to check detached host ownership, and generation-checked signals to prevent PID reuse during teardown. Cross-check known host records and fail closed when a tracked process cannot be verified. Recheck process membership for 15 seconds and report survivors.
4. Run the fixture, then smoke two isolated daemon labs. Run the affected repository and workflow checks, publish a draft into `develop`, and hand the verified head to independent review.

Only explicit invocations start or end a lab. Disk reclaim and evidence retention policy belong to the following slice.
