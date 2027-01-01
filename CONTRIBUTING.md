# Contributing

Regular contributions can lead to a conversation about joining the team.

New contributors should start with bug fixes. Pick an available issue labelled
`bug`, comment to claim it, and open a PR linked to that issue.
Feature work needs core-team approval before you start.

Bug reports, docs, tests, and help investigating issues are welcome too.

[![Discord](https://img.shields.io/badge/Discord-join%20the%20community-5865F2?style=for-the-badge&logo=discord&logoColor=white&logoSize=auto)](https://discord.com/invite/UZv7JjxbwG)

Use Discord for questions and the weekly contributor call.

## Ways to contribute

| Type             | Examples                                       |
| ---------------- | ---------------------------------------------- |
| Code             | Bug fixes; feature work after core-team approval |
| Docs             | README, `docs/`, architecture notes            |
| Triage           | Repro bugs, tighten reports, label suggestions |
| Examples / tests | Recipes, edge cases, flaky-test hunts          |

## Quick start

1. Read [AGENTS.md](AGENTS.md) for setup, commands, and PR requirements.
2. Pick an unclaimed `bug` from [open issues](https://github.com/OrchestratorInc/agent-orchestrator/issues). Check assignees, comments, and linked PRs first.
3. Comment `I'd like to work on this` before starting.
4. Open a PR with `Fixes #123` and describe how you checked the change.
5. Address review feedback. Maintainers review and merge when the required checks pass.

If an issue is waiting for a core-team decision, ask before starting work.

Need the product/run overview first? Start with [README.md](README.md),
[docs/architecture.md](docs/architecture.md), and
[docs/development.md](docs/development.md).

On fresh Linux setups, prefer `cd frontend && npm run package` unless you have also installed distro packaging tools such as `rpm`/`rpmbuild` for `npm run make`.

### Bugs and features

Use the [GitHub issue forms](https://github.com/OrchestratorInc/agent-orchestrator/issues/new/choose) for bugs and feature requests.

Before working on a feature, comment `Can I work on this?` on its issue and
wait for core-team approval there. Feature PRs wait for approval before review.
A maintainer removes `needs-discussion` after approving the feature.

If an issue is misclassified, share its link on
[Discord](https://discord.com/invite/UZv7JjxbwG).

For bugs, only a description is required. Write a short, concrete report in your own words: what you did and what went wrong. When available, add what you expected, steps to reproduce, how often it happens, AO version and OS, or screenshots/a recording. You can report an intermittent bug even if you cannot reproduce it reliably.

Search existing issues when possible; add your observations to a matching issue. Submit from your own GitHub account so maintainers can follow up with the person who experienced the problem. Please don't ask AO Bot to file reports on your behalf.

Agent assistance is welcome. We recommend asking your local coding agent to use the [bug-triage skill](.agents/skills/bug-triage/SKILL.md) to ask useful follow-up questions and gather supporting evidence. The issue body should contain only observations you supplied, without invented steps, impact, or root-cause claims. Keep agent-collected logs, relevant database excerpts, and analysis in separate, clearly labeled attachments; remove secrets and unrelated personal data before sharing. Evidence and screenshots are optional, and can be added later.

For example, ask your local agent:

```text
Use .agents/skills/bug-triage/SKILL.md to help with this bug: <what I observed>.
Ask about missing details that would help, draft a concise report using only
what I tell you, and collect relevant evidence separately for me to attach.
```

Review the draft and attachments before submitting. A clear observation is useful on its own; no diagnosis or proposed fix is needed.

### Pull requests

GitHub fills in a [template](.github/pull_request_template.md). Keep its four headings, write a few words under each, show how it works in a UML diagram and put the details in one comment. The [guide](.agents/skills/pr-description/SKILL.md) says what a reviewer needs to know.
Also follow **PR hygiene** in [AGENTS.md](AGENTS.md): branch from `main`, one issue per PR, conventional commits, explain intentional omissions, and keep CI green for the area you touched.

#### The PR description check

Every PR into `develop` runs the **PR description** check. It fails when:

- a `##` heading from the template is missing, or has nothing under it. `None` is fine.
- a section is longer than the `max-chars` its heading has in the template, 40
  today. Only what a reader sees counts: mermaid diagrams, pictures, attached
  videos, link addresses, table lines, bold and code marks, comments and the
  closing "Generated with Claude Code" line are free. Change a limit in the template.
- a mermaid diagram is not a `sequenceDiagram`, `stateDiagram-v2`,
  `classDiagram` or `erDiagram`, holds a note, or has a line over 80
  characters. Leave the diagram out when there is nothing to draw. For an
  architecture overview, attach a picture. Test results,
  known gaps and objections go in one comment on the PR, which is not checked.
- a ready PR changes a screen (a `.tsx` or `.css` file in the desktop renderer,
  the mobile app or the shared UI, tests aside) without a picture or recording.
  Attach one with `gh pr edit <number> --attach ./after.png`, or write a line
  `No visible change: <why>`. A draft only gets a warning for this.

Edit the description and the check runs again by itself. Do not re-run the old
job: it still has the old text. PRs opened before the start time in
`scripts/pr-description/rules.mjs` get warnings only. Bots are exempt, and a
`chore: sync ...` PR needs the headings but no picture.

From that start time, Claude Code and Codex also refuse a `gh pr create` whose
`--body-file` breaks one of the first three rules, before the PR is public.
Codex skips the hook until you trust it, once per computer: run `codex` in
your main checkout, open `/hooks` and trust it. Codex accounts added in
Orchestrator share that trust. Everything else relies on the check.

### Native CI coverage

Ready PRs targeting `main` run the Linux suites. Ask a maintainer to add
`ci:macos` for macOS helpers, updater or packaging changes, or `ci:full` for
Windows paths, process handling, or other cross-platform changes. `ci:full`
also enables the frontend macOS jobs. Changes to the macOS helpers under
`frontend/native/`, their build scripts, or the DMG assets start the macOS jobs
without a label.

Label changes alone do not restart CI. CI reads the labels when it runs, so
push again or re-run the latest CI run after changing them. Main pushes retain
full native coverage.

### Weekly contributor call

The weekly contributor call is open to everyone. Share your work, discuss PRs,
and suggest features. The time and link are shared on Discord.

## Code of Conduct

This project follows the [Contributor Covenant Code of Conduct](CODE_OF_CONDUCT.md).
By taking part, you agree to uphold it. See that file for how to report a problem.

Thanks for making agent-orchestrator better for the next person who shows up.
