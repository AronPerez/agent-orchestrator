# ao task

Manage the durable backlog that Orchestrator schedules for registered projects on this machine. The queue is machine-local. Its concurrency settings count only sessions started from the backlog; manual starts and issue intake use separate capacity.

## Queue a task

```bash
ao task add --project <project-id> --prompt <instruction> [flags]
```

| Flag | Meaning | Default / Required |
|---|---|---|
| `--project string` | Registered project id | Required |
| `--prompt string` | Instruction for the worker | Required |
| `--name string` | Short display name | - |
| `--priority string` | `urgent`, `high`, `normal`, or `low` | `normal` |
| `--issue string` | Tracker issue id | - |
| `--agent string` | Agent harness override | Project worker default |
| `--model string` | Agent model override | Project worker default |
| `--effort string` | Reasoning effort override | Project worker default |
| `--expires duration` | Maximum wait, such as `12h` or `7d` | `7d` |
| `--json` | Print JSON | - |

```bash
ao task add --project agent-orchestrator \
  --name "Fix flaky test" --priority high \
  --prompt "Diagnose the failing race test and open a focused PR."
```

## List tasks

```bash
ao task ls [--project <project-id>] [--all] [--json]
```

By default, the list shows live queue work. `--all` also includes finished, failed, removed, and expired tasks. Capacity summaries are per project and per machine.

## Remove a queued task

```bash
ao task rm <task-id> [--json]
```

Only queued tasks can be removed. If a task already started, end its linked session instead.

## Move a queued task forward

```bash
ao task bump <task-id> [--priority urgent|high|normal|low] [--json]
```

Without `--priority`, the task moves to the front of its current priority band. With it, the task moves to the front of the selected band.
