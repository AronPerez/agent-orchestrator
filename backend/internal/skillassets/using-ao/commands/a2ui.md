# A2UI chat surfaces (beta)

`a2ui_render` shows a small, native, **read-only** surface in your chat thread,
directly above your final reply. Orchestrator draws it with its own components,
so it matches the app in light and dark themes. The user turns the beta on in
**Settings > Advanced**; Claude Code and Codex chats started while it is on get
the tool from Orchestrator's `ao` tool server.

Use it when peer items or statuses read better as rows than as prose: open PRs
with CI and review state, sessions waiting on the user, failed checks, a list of
artifacts. Use `html_render` for charts, diagrams and mockups, and plain text
for everything else. Ask questions in your reply text: a surface cannot act.

## The call

```json
{"title": "Open pull requests", "messages": [ ...A2UI v1.0 messages... ]}
```

`messages` is a JSON array of [A2UI](https://a2ui.org) v1.0 messages for **one**
surface:

1. `{"version":"1.0","createSurface":{"surfaceId":"open-prs"}}` first.
   Start `surfaceId` with an ASCII letter or digit and use up to 128 characters.
   Later characters may also be `_`, `.`, `:` or `-`. You may omit `catalogId`.
2. `{"version":"1.0","updateComponents":{"surfaceId":"open-prs","components":[...]}}`:
   a **flat** list. One component has the id `root`; parents name their children
   by id in `children`. Each component appears once in the tree.
   Use each id once per update. A later update may replace a component.
   Each update must leave a complete tree, including all referenced children.
3. Optional `{"version":"1.0","updateDataModel":{"surfaceId":"open-prs","path":"/","value":{...}}}`
   for values that `Text.text` or a `Status.label` bind with `{"@path":"/a/b"}`.
   Literal strings are simpler; use them.

Component ids use ASCII letters, digits and `_` only. Start with a letter or
`_` and keep them to 64 characters. Orchestrator reports renames such as
`pr-table` to `pr_table`.

## Components

Every component has `id` and `component`, and may have `weight` (flex weight in
a Row or Column) and `@accessibility` (`label`, `description`) for screen
readers. Protocol `@accessibility` also accepts `live` (`off`, `polite`,
`assertive`) and `hidden` (a boolean or binding).

| Component | Properties |
|---|---|
| `Text` | `text` (required); `variant`: `body` (default), `secondary` (muted), `caption` (compact metadata), `heading` (at most one per surface), `code` (a command, path or other code-like value) |
| `Column` | `children` (required, array of ids); `gap`: `tight` 4px, `normal` 8px (default), `group` 16px; `divided: true` makes a shared list with hairlines between rows |
| `Row` | `children` (required); `gap`; `align`: `start`, `center` (default), `end`, `baseline`; `justify`: `start`, `end`, `spaceBetween`; `wrap` |
| `Table` | `columns` (required, 1-10): `{"key","label","kind"}` with `kind` `text` (default), `code`, `number` (right-aligned), `status`, `entity`; `rows` (required, up to 200): objects keyed by column key; optional `caption` |
| `Status` | `state` (required, below); `label` (required, short sentence case) |
| `EntityLink` | `kind` and `ref` (required, below); optional `label` |

A `status` cell is `{"state":"passed","label":"Checks passed"}`. An `entity`
cell is `{"kind":"pullRequest","ref":"acme/app#331","label":"#331 Fix cache lock"}`.
Any cell may instead be plain text. Use `""` for an empty cell. Send large
identifiers as strings to prevent rounding during JSON processing.

### Status states

| State | Means |
|---|---|
| `needsYou` | waiting on the user |
| `working` | running now |
| `validating` | checks running |
| `inReview` | waiting for review |
| `passed` | checks or tests passed |
| `ready` | a pull request is ready to merge; never for passing checks |
| `merged` | merged |
| `failed` | failed or errored |
| `idle` | nothing happening |

### EntityLink references

The app opens the object when it knows it (a session it lists, a pull request a
session owns, a file or artifact of this session, a decision) and shows a plain
label otherwise, as it always does for a branch. Opening only navigates; you
never give a URL.

| `kind` | `ref` |
|---|---|
| `session` | session id, `agent-orchestrator-48` |
| `pullRequest` | `owner/repo#123` |
| `decision` | decision id, `dec_1a2b...` |
| `artifact` | file path in the session's artifact directory |
| `file` | workspace-relative path, `backend/internal/a2ui/a2ui.go` |
| `branch` | branch name, `feat/cache-lock` |

## Rules

- **Read-only.** There are no `Button`, `ChoiceList` or input components, no
  `action`, and no functions (`@call`). A surface with them is refused. Merging,
  approving, deleting and answering decisions stay app controls; point the user
  to them in your reply.
- No URLs, HTML or Markdown: text is drawn as plain text and links are never
  made from it. Name Orchestrator objects with `EntityLink` or entity cells.
- Sentence case. No ALL CAPS and no emoji.
- Show state truthfully, one `Status` per item. Order by what the user asked
  for, or by what needs them first.
- Peer items are a `Table` or one divided `Column`, never a stack of cards, and
  never a divided Column inside another.
- Keep it compact: no heading when your reply already says it. The surface sits
  above your reply; do not describe or repeat it there, add only what it leaves
  out.
- Limits: 128 KiB per call, 300 components, 200 table rows, 10 columns, 2,000
  characters per string.

If the call is refused, the result lists every problem. Fix them all and call
once more. Notes in a successful result are for your next surface.

## Example

```json
{
  "title": "Open pull requests",
  "messages": [
    {"version": "1.0", "createSurface": {"surfaceId": "open-prs"}},
    {"version": "1.0", "updateComponents": {"surfaceId": "open-prs", "components": [
      {"id": "root", "component": "Table",
       "columns": [
         {"key": "pr", "label": "Pull request", "kind": "entity"},
         {"key": "ci", "label": "CI", "kind": "status"},
         {"key": "review", "label": "Review", "kind": "status"},
         {"key": "session", "label": "Session", "kind": "entity"}
       ],
       "rows": [
         {"pr": {"kind": "pullRequest", "ref": "acme/app#331", "label": "#331 Fix cache lock"},
          "ci": {"state": "passed", "label": "Passed"},
          "review": {"state": "ready", "label": "Approved, ready to merge"},
          "session": {"kind": "session", "ref": "app-44"}},
         {"pr": {"kind": "pullRequest", "ref": "acme/app#334", "label": "#334 Retry flaky upload"},
          "ci": {"state": "failed", "label": "2 checks failed"},
          "review": {"state": "needsYou", "label": "Changes requested"},
          "session": {"kind": "session", "ref": "app-47"}}
       ]}
    ]}}
  ]
}
```
