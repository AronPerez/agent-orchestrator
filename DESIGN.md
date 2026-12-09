---
name: agent-orchestrator-design-system
description: "Use for any renderer UI, visual polish, component, layout, theme, motion, or interaction change in Agent Orchestrator. Read before proposing or implementing visual work."
---

# Design system — Agent Orchestrator

Agent Orchestrator (AO) is serious desktop software for supervising parallel AI coding work. It makes the state of a project legible: what is running, what needs a human, what is safe to ship, and where intervention will have the most leverage.

This is a product UI, not a marketing site. It must feel calm under sustained use, reward scanning, and preserve the terminal as a first-class working surface.

## Reference boundary and migration stance

This guide is deliberately based only on these approved visual references: the app shell; sidebar and its project section; tooltips; iconography; typography; tokens and themes; borders, shadows and outlines; the New Task, Clone Repository, Settings and Add Project flows; dropdowns used in Settings and New Task; and the kanban board with its cards.

Do **not** infer a visual rule from another AO screen merely because it exists today. Much of the application is still being de-slopped. Existing rounded cards, isolated borders, shadows, all-caps metadata, extra helper copy, or one-off button styling outside the approved references are migration debt, not precedent.

The guide is a future-state standard and a review tool. When current code conflicts with it, preserve functional behavior but move the surface toward this standard in the smallest safe change. Do not copy a legacy inconsistency into new work.

### Reference implementation map

Use these files to inspect the approved references. They show current behavior and component boundaries; this guide decides which details are intentional future-state rules.

| Surface | Primary reference files |
| --- | --- |
| App shell, page layout, topbar | [center-panel shell](frontend/src/renderer/components/CenterPanelShell.tsx), [page topbar](frontend/src/renderer/components/PageTopbar.tsx), [shell styles](frontend/src/renderer/styles.css) |
| Home landing | [HomePage](frontend/src/renderer/components/HomePage.tsx), [NavRowHighlight](frontend/src/renderer/components/NavRowHighlight.tsx) |
| Sidebar, sidebar buttons, project rows | [Sidebar](frontend/src/renderer/components/Sidebar.tsx), [sidebar primitive](frontend/src/renderer/components/ui/sidebar.tsx), [Button](frontend/src/renderer/components/ui/button.tsx), [NavRowHighlight](frontend/src/renderer/components/NavRowHighlight.tsx) |
| Shell resize grips | [ResizeHandle](frontend/src/renderer/components/ResizeHandle.tsx), [useResizable](frontend/src/renderer/hooks/useResizable.ts) |
| Tokens, themes, typography | [tokens](frontend/src/styles/tokens.css), [renderer semantic styles](frontend/src/renderer/styles.css), [docs tokens](frontend/src/docs/src/styles/tokens.css) |
| Tooltips, icons, buttons | [Tooltip](frontend/src/renderer/components/ui/tooltip.tsx), [Button](frontend/src/renderer/components/ui/button.tsx), [icon usage](frontend/src/renderer/components/icons.tsx) |
| Shared dialog and field primitives | [Dialog](frontend/src/renderer/components/ui/dialog.tsx), [Input](frontend/src/renderer/components/ui/input.tsx), [Label](frontend/src/renderer/components/ui/label.tsx) |
| New Task and its selectors | [New chat page](frontend/src/renderer/components/NewChatPage.tsx), [New Task dialog, cloud projects only for now](frontend/src/renderer/components/NewTaskDialog.tsx), [turn settings bar](frontend/src/renderer/components/chat/TurnSettingsBar.tsx), [task launch hook](frontend/src/renderer/components/TaskComposer.tsx), [settings option menu](frontend/src/renderer/components/settings/SettingsOptionMenu.tsx) |
| Clone Repository and Add Project | [Clone Repository](frontend/src/renderer/components/CloneRepositoryDialog.tsx), [Add Project flow](frontend/src/renderer/components/CreateProjectFlow.tsx), [agent sheet](frontend/src/renderer/components/CreateProjectAgentSheet.tsx) |
| Settings and settings selectors | [Settings dialog](frontend/src/renderer/components/SettingsDialog.tsx), [global settings](frontend/src/renderer/components/GlobalSettingsForm.tsx), [project settings](frontend/src/renderer/components/ProjectSettingsForm.tsx), [Select](frontend/src/renderer/components/ui/select.tsx), [Dropdown menu](frontend/src/renderer/components/ui/dropdown-menu.tsx) |
| Kanban board and cards | [Board route](frontend/src/renderer/components/SessionsBoard.tsx), [renderer adapter](frontend/src/renderer/components/SessionsBoardAdapters.tsx), [shared board/card view](packages/product-ui/src/SessionsBoardView.tsx), [board state presentation](frontend/src/renderer/lib/session-presentation.ts) |

When a referenced file and this guide disagree, follow this guide for new work and log a targeted migration rather than spreading the discrepancy.

## 1. Product and reader

- **Reader:** an engineer coordinating several coding-agent sessions, often while switching among repositories, terminals, pull requests, and reviews.
- **Reader's job:** understand the current state in seconds; open the right session; make a precise intervention; return to the board without losing context.
- **Core object:** a session. Each session carries a task, agent, worktree, conversation or terminal, files, PR, checks, review facts, and derived status.
- **Memorable promise:** “I can run several agents without losing the thread.”
- **Product posture:** operational, technically literate, compact, direct. AO does not pretend that software delivery is effortless; it makes the work visible and tractable.

### Working preferences for design changes

- Prefer direct implementation over a long planning conversation when the intended change is clear. Inspect the existing component and nearby primitives first, then make the smallest coherent change.
- Keep updates and handoffs concise. Explain the user-visible result, meaningful tradeoffs, files or surfaces affected, and verification status; do not narrate routine tool use.
- Preserve unrelated work in a dirty worktree. Do not reset, overwrite, or broaden a change without explicit scope.
- Reuse existing primitives, tokens, and interaction patterns before proposing a new abstraction. If a visual mismatch is local, fix it locally.
- Verify visual changes with the narrowest relevant tests and, when possible, the real renderer surface. Report pre-existing verification blockers separately from regressions introduced by the change.
- Treat repeated feedback as a design rule. When a preference recurs—compact copy, sentence case, alignment, no redundant subtext—encode it here instead of solving it as a one-off.

### Non-negotiable hierarchy

When design requirements compete, preserve them in this order:

1. Truthful operational state and safe actions.
2. The user's active task and their next useful action.
3. Terminal, conversation, file, PR, and review context for the active session.
4. Fast scanning across projects and sessions.
5. A coherent visual system and refined motion.

Never use visual polish to obscure a state transition, destructive action, connection failure, or uncertainty.

## 2. Visual thesis

**Dark-first precision instrument.** AO is a low-glare, near-neutral control surface with calm typography, disciplined color, and dense but breathable information. The visual result should feel more like a thoughtful desktop tool than a generic SaaS dashboard.

- **Decoration:** minimal. Type, alignment, spacing, surface tone, and only necessary one-pixel boundaries establish hierarchy.
- **Material:** layered charcoal surfaces—not pure black—with small tonal shifts reserved for nesting, hover, and elevation.
- **Color:** rare, semantic, and stateful. A colored element must answer “what does this mean?”
- **Shape:** modest radius, not a field of pills. A rounded control should read as a control; a panel should read as one composed container; ordinary metadata should remain text.
- **Density:** compact by default. AO is used all day and needs high information capacity without cramped target sizes.
- **Personality:** quiet competence. No gradients, glass, glow, stock imagery, decorative textures, emoji, or novelty visual language in the working UI, except the transient glass surfaces defined below.

## 3. App architecture expressed visually

AO has one persistent shell; routes replace the center surface rather than replacing the app's orientation.

### Shell

- **Sidebar:** persistent project navigation and global utility. It answers “where am I?” and “what can I switch to?”
- **Center:** the primary task surface: home, board, session, terminals, settings, or setup.
- **Inspector:** contextual detail and secondary actions. It is collapsible, resizable, and must never make the center task unreadable.
- **Topbar/titlebar:** orientation and high-value actions only. It must not duplicate the entire page's controls.

The layout is desktop-first. On constrained widths, preserve task content first, compact or hide sidebar chrome second, and collapse secondary inspector content before reducing control targets below usable size.

### Route rules

- **Home:** intentionally minimal. It introduces the next meaningful action, not a fake dashboard.
  - One centered column (`max-w-[640px]`); no decorative upward translate.
  - "Star us" is a quiet text link with dashed underline on hover — never a filled button, accent pill, or bordered card.
  - Primary actions are a 2×2 grid; standalone agent is a grid cell (New cloud project takes that cell when Developer Mode and Cloud are on), never a full-width extra row. Card labels state user intent: Import a repo, Open a local folder, Open a workspace, New cloud project, Start a standalone agent. Connect Mobile stays in settings — not on home.
  - Recent project rows use shared `NavRowHighlight` (same growing pill as sidebar), not a flat `hover:bg-interactive-hover` wash. On home the pill fills with `bg-card` so a hovered row matches the action cards.
- **Board:** the operational overview. Each lane has a semantic reason to exist and derived status determines placement.
- **Session:** the working room. The conversation or terminal is primary; tabs, files, PRs, and inspector are supporting context.
- **Terminals:** a dedicated surface for standalone shells; do not accidentally route users here from unrelated project-board shortcuts.
- **Settings:** a deliberate configuration surface with grouped sections, explicit save feedback, and no dashboard chrome masquerading as preferences.

### Shell resize grips

Sidebar and inspector share `ResizeHandle`. Do not regress:

- On hover only, a 2px line is drawn over the **center-pane border** (sidebar: `.center-panel-surface` left; inspector: panel `border-l`), fading out at the top and bottom, with a short opacity fade in/out. No pill, nothing painted on click/drag, not always-visible.
- The line is pure CSS inside the hit strip (no JS positioning); `useResizable` stays the only width integrator.
- While dragging, width **must stop at the same min/max as the panel**. Never follow raw `clientX` past limits. Inspector also clamps against computed CSS `max-width` (`--session-inspector-max-width`); prop/`rangeRef` max alone is insufficient.
- Call sites must pass the same `minWidth`/`maxWidth` as `useResizable`.

### Brand → home

The sidebar brand mark/name is the home control. Click navigates home. Do **not** add hover or focus fill behind the brand (`[data-sidebar-brand]` opts out of `.sidebar-focusless` wash in `styles.css`).

## 4. Navigation and project rows

The sidebar is a compact directory, not a second dashboard.

- Use a quiet sentence-case section label only when a section needs disambiguation. Prefer no label to ornamental chrome. Never use ALL CAPS labels.
- Projects form one shared list container: no card gap and no individual row border. Use a subtle divider only between sibling rows.
- Project rows are compact: 28–32px visual height in expanded rail, 12–13px label text, and 14px folder/provider icon. Keep the hit target at least 32px high.
- Project icon/avatar and label are the primary scan anchors. Do not place status pills, branches, diffs, or PR counts in the row by default.
- Expanded sessions are visibly children through indentation and reduced contrast, never through heavy nesting or permanent decorative rails.
- The active project/session uses restrained surface contrast plus a clear selection cue; blue is acceptable for focus/active edge, not as a broad row fill.
- Row actions appear on hover or focus without moving the label. Actions must not change the row's measured width or trigger navigation.
- The collapsed rail is icon-first and keeps tooltips, keyboard focus, and fixed titlebar controls usable.
- Interactive nav rows share `NavRowHighlight`: host backgrounds stay transparent on hover/active/focus; the growing pill owns the fill. Keyboard focus uses `:focus-visible` (not `:focus-within`) so mouse click focus does not stick the pill on.
- Sidebar chrome uses `top`/`bottom` (not `inset-y` + `h-svh`) so `top-(--sidebar-chrome-offset)` can clear the titlebar without fighting a second height constraint.

## 5. Operational state and color

Status is derived from durable runtime, PR, CI, and review facts. The renderer communicates it; it does not invent or store a separate display truth.

### Semantic mapping

| Meaning | Token / visual treatment | Use |
| --- | --- | --- |
| Working | `--color-status-working` / #60a5fa | active spinner, live activity, progress that is currently observed |
| Needs human input | `--color-status-needs-you` / #f06445 | blocked, question, actionable interruption |
| Validating | `--color-status-validating` / #e58bb5 | AO is turning the PR: checks, review pass, or fixing feedback |
| Review / caution | `--color-status-in-review` / #f59e0b | review pending, changes requested |
| Ready / success | `--color-status-ready` / #4ade80 | mergeable, approved, completed actionable success |
| Merged | `--color-status-merged` / #c084fc | historical terminal completion state |
| Failure | `--color-status-exited` / `--destructive` | failed CI, destructive or failed operation |
| Idle / unknown | muted or passive tokens | neutral, not a hidden failure |

### Status glyph rules

Use one fixed status slot where status belongs. Prefer an icon/glyph over a prose badge.

1. If the session is actively working, show the working spinner in `--color-status-working`.
2. Otherwise, if a PR is relevant, show the PR glyph tinted by its actionable state.
3. Otherwise, show a dot: amber/red for attention, muted for idle/complete.

Sidebar session rows apply these rules with distinct shapes, so colour is never the only signal:

- Working: blue spinner (`--color-status-working`). The title sweep is tinted toward the same blue at low strength (40% mixed into the foreground). The open row keeps the spinner without the sweep, and reduced motion stops both.
- Waiting on the user (a question, a decision or a permission prompt): amber question mark with no circle (`--color-status-in-review`). A question is not an error, so it never takes the red.
- CI failing, merge conflicts, changes requested: red alert icon. A person's review next: amber alert icon. The question mark and the review alert share the amber and differ only by shape: `?` is the agent asking you, `!` is a review that is yours.
- Ready to merge: green pull-request icon. Merged: dimmed purple merge icon.
- A session that changed since the user last opened it: filled muted dot. Once opened: hollow muted ring. The dots stay grey so the sidebar's colour goes to working and to what needs the user.
- A collapsed project shows its strongest state, in this order: an amber question mark in place of its icon when any session waits on the user (an amber corner dot in the icon rail); otherwise its icon keeps the orchestrator button's corner dot, breathing muted while any agent works and solid accent for an unopened finished turn.

Do not show multiple competing status chips on a session card or sidebar row. Text labels are allowed when needed for accessibility, an empty state, an inspector summary, or a decision the user must make.

## 6. Tokens: source of truth

Do not introduce one-off hex values, arbitrary radius, or unreviewed spacing. Use `frontend/src/styles/tokens.css` and the semantic aliases in `frontend/src/renderer/styles.css`.

### Surface stack

- Canvas: `--color-bg-primary`
- Raised card / grouped content: `--color-bg-secondary`
- Hover or selected sub-surface: `--color-bg-tertiary` or `--color-interactive-active`
- Popover / modal elevation: `--color-bg-elevated`
- Sidebar: `--color-bg-sidebar`
- Terminal: `--color-bg-terminal-opaque` as a painted surface; preserve terminal-specific text colors
- Boundaries: `--color-border` for ordinary hairlines; `--color-border-strong` only when separation must survive dense content

### Text stack

- Primary content: `--color-text-primary`
- Secondary explanation: `--color-text-muted`
- Passive metadata / de-emphasized chrome: `--color-text-passive`
- Code and links: `--color-text-markdown-code` and `--color-text-markdown-link`
- Never reduce essential task information to passive contrast.

### Accent rules

- `--color-accent` is for the live edge: primary action, focus ring, meaningful selected state, or progress.
- Success, warning, and destructive colors never decorate neutral UI.
- Do not use color as the only state signal. Pair it with a distinct icon, label, position, or action affordance.

## 7. Typography

Use the font tokens. On macOS they resolve to the system faces (SF Pro / SF Mono); elsewhere to the bundled Geist families. Do not add a new web font or substitute a generic font for visual novelty.

- **UI and body:** `--font-family-base` (`-apple-system` on macOS, `Geist Variable` elsewhere).
- **Code, terminal, compact labels:** `--font-family-mono` (`SF Mono` on macOS, `Geist Mono Variable` elsewhere).
- **Weights:** 500 medium for controls and small hierarchy; 600 only for headings, selected values, and genuinely primary emphasis.
- **Numbers:** use tabular figures for metrics, timestamps, diffs, and columns where alignment matters.

### Type scale

| Role | Token | Intended use |
| --- | --- | --- |
| Nano | 8px | exceptional compact rail chrome only |
| Micro | 10px / `--font-size-xs` | compact metadata and tight pills |
| Caption | 11px / `--font-size-caption` | lane labels, secondary labels, compact metadata |
| Secondary | 12px / `--font-size-sm` | helper copy and compact list detail |
| Dense control | 13px / `--font-size-base` | buttons, board controls, project rows |
| Body | 14px / `--font-size-md` | readable prose and normal UI content |
| Dialog title | 15px / `--font-size-subtitle` | modal and section titles |
| Empty state | 17px / `--font-size-heading-sm` | short guidance headings |
| Page heading | 21–22px | route-level title only |

Use sentence case everywhere a user reads or acts: page titles, buttons, menu items, field labels, section labels, statuses, and compact metadata. Mono is for code-like values (branches, paths, repository URLs, commands, aligned numbers), not for making ordinary UI feel technical. Never use ALL CAPS labels.

## 8. Spacing, dimensions, and shape

### Spacing

The base unit is 4px. Use the token scale, with 4/6/8/10/12/14/16/18px as the normal dense rhythm. Use 24/32/40px for meaningful section separation, not for routine card padding.

- In a component, keep label → value → helper text close.
- Between peer controls, use 4–8px.
- Between related groups, use 12–16px.
- Between distinct regions, use 20–32px.
- Avoid gaps that only exist to make cards feel separate; let containment and dividers do the work.

### Fixed dimensions

- Compact icon control: 20–24px.
- Standard compact control: 28–32px.
- Board action: 30–36px.
- Minimum pointer target for an ordinary row: 32px; use 36px when the interaction is high-frequency or imprecise.
- Default sidebar: 240px; icon rail: 48px; mobile overlay: 288px.
- Page and session topbar row: 36px on every platform. Windows adds its own 36px window titlebar above the panel.

### Radius and borders

- Borders are exceptional structure, never default decoration. Start with spacing, alignment, type, and a restrained surface shift.
- A hairline is 1px and may separate durable regions: shell panes, a modal from its backdrop, a shared list's adjacent rows, a board lane boundary, or an input's hit area when contrast needs it.
- Do not give every card, row, input group, and nested region its own outline. Never add a border simply because a component is rectangular.
- `--radius-xs` and `--radius-sm` suit tiny controls; `--radius-md` suits buttons and inputs; `--radius-lg` is the maximum routine component radius.
- `--radius-panel` is reserved for route-level framed surfaces and larger dialogs.
- `--radius-full` is only for avatars, dots, and intentional pills.
- Shadows are elevation cues for transient layers only: dialogs, menus, and tooltips. Filled buttons use inset shading plus a barely-there 1% outer shadow (see Buttons), never a visible lift or glow. No permanent card shadows, glow, or decorative drop shadow.
- Focus is not decoration: use the semantic focus ring/outline with sufficient contrast. Never remove it or replace it with a barely visible background shift.
- Avoid cards inside cards. If hierarchy is weak, fix spacing, typography, or surface contrast before adding another border.

## 9. Components and interaction contracts

### Buttons

- One clear primary action per focused region. It uses accent fill or strong foreground contrast.
- Primary and accent labels use medium (500). Filled buttons choose black or white text with the selected 22% lighter bias against their resting fill and keep that text color on hover and press; primary/accent theme tokens provide the same selection for older browsers. This is a visual preference, not a guarantee of minimum WCAG contrast.
- Secondary actions use a quiet surface; tertiary actions are text/icon controls. An outline is a contrast fallback, not the default secondary-button style.
- Icon-only buttons require an accessible label and tooltip when their meaning is not universally obvious.
- Destructive actions require destructive color and confirmation when the operation is difficult to reverse.
- Destructive color is shared across palettes: Gruvbox red, `#fb4934` in dark mode and `#9d0006` in light mode.
- Disabled states explain why when the missing prerequisite is not obvious.
- Every action is a `Button` (`components/ui/button.tsx`); never a raw `<button>` outside `components/ui/`. Rows, cards, tabs and disclosure toggles use `Pressable` (`components/ui/pressable.tsx`); a dialog ✕ uses `CloseButton`.
- Pick the variant for what the action means, not for a look: `primary` (the one main action), `accent` (brand-blue decision the turn waits on: approve, open link), `secondary` (quiet surface), `ghost`, `quiet` (muted toolbar/row actions), `destructive` (danger fill), `destructive-ghost` (remove/delete/kill), `link` (inline text), `outline` (contrast fallback only). Sizes: `xs` 24, `sm` 28, `default` 32, plus `icon-xs`/`icon-sm`/`icon`; `shape="pill"` only for chips. A `className` adjusts layout, never the variant's color, height or hover.
- Ghost-family buttons (`ghost`, `quiet`, `destructive-ghost`) hover with the sidebar's growing pill. On-states come from `aria-pressed`, `data-state="open"` or `data-active="true"`, not from swapping variants. Tabs keep `role="tab"` + `aria-selected` and add `data-active` for the look.
- Topbars, settings, and modal footers use the same `Button` variants as the rest of the app. Topbar icons use `quiet` with `size="icon-sm"`; there is no separate topbar button family.
- Filled buttons adapt daisyUI's inset highlight (12%) and bottom shade (8%) over an edge 13% darker than the fill, with a barely-there 1% outer shadow and no glow. Pressing deepens the background without moving the button. Toggle/open states keep that pressed surface. Buttons, rows, and other controls never scale or shift on press.

### Tooltips and iconography

- Use Lucide icons through the existing shared icon/button primitives. Icons are functional marks, never decoration or a substitute for a missing information hierarchy.
- Default UI icons are 14–16px; use 12px only for dense metadata and 18–20px only for a high-level source choice or empty-state action. Do not enlarge an icon merely to fill empty space.
- Keep stroke weight, optical size, and alignment consistent with nearby controls. Do not mix filled, multicolor, emoji, or custom illustration styles into the working UI.
- A tooltip names an icon-only action, disambiguates a truncated value, or reveals a compact metric. It must be a short phrase, not a paragraph, help article, or duplicate of visible text.
- Tooltips appear after the existing deliberate hover delay, never block pointer interaction, and remain available to keyboard focus. They should use elevated surface contrast and at most a subtle transient elevation—no dramatic shadow, animation, or callout treatment.

### Inputs, dropdowns, menus, and dialogs

- Labels precede inputs. Placeholder text is an example, never the sole label.
- Validation appears close to the field and uses both wording and semantic color.
- Select/dropdown triggers use the secondary button inset surface; chat composer selectors use the ghost hover pill. Switches use inset track/thumb shading, background-only press feedback, and a sliding thumb with reduced-motion support.
- A select/dropdown trigger is one compact control: selected value first, chevron second; it should not add a second visible label when the surrounding field label already establishes meaning.
- Dropdown content is a single elevated surface with a quiet edge, consistent item height, clear selected/focus state, and dividers only between meaningful groups. Never make each option a separately bordered mini-card.
- Settings and New Task selectors use the same shared menu/select primitive and option rhythm. Model, agent, mode, and settings choices must not invent bespoke pills or popovers.
- Menus group related actions, separate destructive actions once, preserve focus order, and close after a completed single-choice action. Do not use a tooltip to explain a menu item that can be named clearly.
- A menu, popover or hover card opens on its final contents. Read whatever it shows (open targets, counts, lists, previews) before it opens: when the pointer rests on its trigger or row, or at once on a press or focus. Never open on a placeholder row that later swaps, grows or reorders; a layout shift inside an open overlay is a bug.
- Dialogs interrupt for a real decision; do not use them for ordinary navigation or success confirmation.
- Dialogs retain the route context beneath them and restore focus to the trigger on close.

### Modal composition

Every modal is one composed, elevated surface: a restrained overlay, one clear title, one visible way out, the decision/form body, and a concise action area when needed. The way out is Cancel or the corner ✕, never both: a dialog whose footer has Cancel has no ✕ (clicking outside and Escape still close it), and a dialog with no Cancel (Settings, viewers, a step that hides its footer button) keeps the ✕. Cancel is always named Cancel, never No. Modal content has no ornamental header band, no nested card stack, no gradient, and no explanatory prose unless it changes the user's decision.

Cmd+K, the board's archive, the keyboard shortcuts list (Cmd+/), and the cloud New task dialog may use the shared `overlay-glass` surface to keep the underlying task visible. This exception is limited to those transient surfaces: use the shared background and blur tokens, preserve text contrast, and fall back to a solid surface in translucent windows or when reduced transparency is requested.

- **Clone Repository:** compact back, title, and close controls establish its place in the Add Project sequence. Repository URL is code-like and uses mono; owner/provider identity may be an unobtrusive visual cue. Destination is one full-width chooser row with its action embedded at the trailing edge. Validate after intent to continue and place field errors directly below the field; do not turn errors into a large alarm card.
- **Add Project:** present one decision at a time. With Cloud on, the first step is two tiles, On this computer and the cloud tile, with one line each saying where agents run; the local sources come only after On this computer. The cloud tile's copy is a per-install experiment: Cloud with where it runs, or Orchestrator Cloud with what it does for you and a price badge (the free hour, or Starter; never Pro) after the label in the outline `Badge`. The sources (Import a repo, Open a local folder, Open a workspace, Start a standalone agent) are a 2×2 grid of the same tiles, matching the Home grid. A tile is borderless: a faint `interactive-hover` fill at rest, `interactive-active` on hover with no transition, a bare muted icon aligned with the title, and one short line saying why you would pick it, not restating the label. Steps cross-fade in place while the panel springs to the new height; nothing slides sideways. Cloud sign-in and project creation remain part of this same flow rather than a competing dashboard.
- **Settings:** use one modal split into a quiet navigation rail and a content pane. The rail is a list of compact icon-and-text rows with a restrained selected surface; it is not a collection of pills. The content pane gives the active section one sentence-case title, fields in logical groups, and no redundant introduction. Each group is one card with no outline: a filled background groups it and hairline dividers separate its items (rows fit their content with 10px vertical padding); the page title and section headings share the rows' 16px text inset. For project settings, keep the persistent save action anchored in the rail/footer position so it is predictable and does not float beside every field.
- **Errors and status:** show error text close to the failed action or field. Reserve a full-width alert region for a blocking, form-level failure; it is a state treatment, not a permanently outlined component.

#### Settings language and agent-management rules

- Settings names describe the user's job, not internal vocabulary. Use **Agents** for installing and configuring agent tools, and **Accounts** for signing in and managing Codex accounts. Do not use “Harness” or “Subscriptions” as navigation labels for these surfaces.
- Remove introductory copy when the title, control, or nearby status already explains the task. Keep only text that changes a decision, explains a failure, or provides a required next step.
- Use concise, sentence-case labels and ordinary search placeholders such as “Search agents”. Avoid trailing ellipses in simple search fields and avoid repeating the same context in a label, placeholder, and subtext.
- Agent installation rows use one shared install control: a ghost **Install · <method>** button with a borderless chevron menu for other methods. The installed state is terminal: show muted **Installed** text (not a button), hide installation details, and do not show a separate check icon or retry/details affordance.
- When a completed install method is trustworthy, the secondary line may say “Installed via Homebrew”, “Installed via npm”, or “Installed via Official”. Never display internal cache fingerprints, hashes, or other implementation identifiers as user-facing versions.
- Installation details are an expandable disclosure below the row's primary controls. Animate the details region between collapsed and expanded states, keep the disclosure control below the details, and align the content with the agent icon/list edge.
- Icon-only actions must have an accessible name and a tooltip when their meaning is not obvious. If a text action already fits naturally, prefer the text action over an icon-only control.

### Kanban board and cards

- The board is the project’s operational overview, not a KPI dashboard. The canonical delivery lanes are Working, Needs you, In review, and Ready to merge; archive is a separate history state.
- The archive is not part of the board surface. A quiet Archived sessions button with its count sits under the lanes (30px, with an even 4px gap to the row's divider and the panel's bottom and left edges, so its label sits on the sidebar footer row's line) and opens the archive in the Cmd+K surface: a full-height modal (it keeps its size however few cards match) with a focused search field over a grid of the archived sessions as compact board cards (same menu and actions; no Terminated status, PR progress line or footer strip: the title, then the branch with the time at its end, then the PRs on their own line), at least three to a row, every card in a row as tall as the tallest, newest first. One selection lights one card (the hover fill and a `border-strong` edge, switched instantly with no fade): the arrow keys move it through the grid as laid out (Left/Right one card within the row, stopping at its ends, Up/Down one row in the same column, Home/End, PageUp/PageDown), and the pointer takes it only when it actually moves. The search field keeps focus and points at the selected card (a combobox over a grid, since each card holds its own buttons and links). Enter or a click opens the session; ⌘↵ restores the selected card; ⌘⌫ asks to delete it through the same confirm as its trash button (from the search only when there is no text before the caret, so it never takes over text editing). Tab walks the selected card's own controls, then the close ✕, then back to the search. The search bar ends in the dialog's close ✕, and Cmd+K's Archived sessions (current project) and Archived sessions in a sidebar project's ⋮ and right-click menu (one shared list, with the count trailing, hidden while the archive is empty) open the same modal. Every entry point to it is named Archived sessions, a place, never a bare Archive, which reads as archiving the project; Archive stays the verb for archiving one session. It opens over whatever page is showing, never navigating there (only opening or restoring a session from it moves the user), and closing it leaves the page as it was.
- Lanes are one continuous grid separated by shared vertical dividers, with a compact header: semantic dot, sentence-case name, and count. Do not turn every lane into a rounded panel.
- A board card represents one session—the legitimate exception to “no individual borders.” It is an actionable object with a bounded, draggable/clickable area. Keep its edge quiet; attention is expressed by the single semantic status treatment, not extra colored strips, badges, or shadows.
- Card information order: agent avatar + task title; branch only when it adds identity; PR/review evidence only when present; one derived status line; then compact time/usage metadata. Avoid duplicate status words, repeated provider names, and metric clutter.
- Title gets the visual weight. Avatar is small and recognisable, branch is mono and muted, PRs are compact evidence links, and timestamps/numbers use tabular figures where they scan in columns.
- One fixed action slot may appear on hover/focus without shifting the title. Destructive action remains visually quiet until intentional hover/focus but always keyboard reachable.
- Needs-human attention may use the dedicated semantic color and restrained motion. Do not pulse multiple cards, animate lane counts, or make success/caution states compete for attention.

### Shared-list rule

When several peer objects are primarily chosen or scanned—projects, settings sections, source choices, dropdown options—use a shared surface with adjacent rows and subtle dividers where necessary. Use individual cards only when each object carries a distinct, actionable operational payload, as board sessions do. Settings cards follow this with no outline: the filled background groups them and hairline dividers separate the items (rows fit their content with 10px vertical padding).

### Terminal and conversation

- The terminal is a working surface, not a decorative dark panel. Preserve its own palette, contrast, scroll behavior, and selection semantics.
- Never layer translucent UI or decorative gradients over live terminal content.
- Chat and TUI are alternate interfaces for the same session. Their surrounding orientation and actions must remain coherent across mode changes.

## 10. Motion, transitions, and feedback

Motion is functional and modest.

- Every UI transition takes a step from the duration scale in `frontend/src/styles/tokens.css`. In Tailwind use `duration-<step>`; in CSS use `var(--duration-<step>)`. Code that can't read CSS variables (framer-motion, `element.animate`, the annotation overlay injected into web pages) imports the mirror in `frontend/src/renderer/lib/motion.ts`, which `motion.test.ts` keeps in sync:
  - `quick` 80ms: exits and overlay fades.
  - `fast` 120ms: hover, color, icon, and small opacity changes.
  - `normal` 150ms: small state changes, menus opening.
  - `moderate` 200ms: entries such as toasts, rows, and accordions.
  - `slow` 250ms: larger entries and fades, docks.
  - `panel` 280ms: the sidebar and shell settling, where layout must stay spatially legible.
- Never write a literal duration (`180ms`, `duration-200`, `duration: 0.18`) or curve (`cubic-bezier(...)`, `ease`, `"easeOut"`) for UI motion. Easing comes from `--ease-out`, `--ease-in-out` or `--ease-drawer` (`ease-out` and `ease-in-out` in Tailwind; `EASE_OUT`, `EASE_IN_OUT`, `EASE_DRAWER` in TS). Keep standard UI under 300ms. Loops (pulses, shimmers, sweeps), springs, and the onboarding illustrations keep their own rhythm timings.
- Panels the user toggles repeatedly (both sidebars) open and close on `SHELL_SPRING` in `motion.ts`, a critically damped spring that settles in about `panel`, not on a duration and curve: a click mid-motion keeps the velocity, so the panel slows, turns and lands instead of snapping (a reversed CSS transition replays in a fraction of its time). The inspector rail never slides: it stays at its open position and a clip sweeps across it with the gap, so its content does not move. A toggle re-renders only the rail and its button, never the chat beside it.
- Keyboard-triggered surfaces opened many times a day (Cmd+K, the archive search) open and close without animation. Nothing scales up from or down to `scale(0)`; start at 0.95.
- Use ease-out (`--ease-out`, `cubic-bezier(0.23, 1, 0.32, 1)`) for both entry and exit, so motion starts at once; never ease-in, which starts slow and reads as lag. Use ease-in-out only for elements already on screen that move or morph.
- The working spinner/pulse may animate to show liveness. Do not animate text, metrics, or layout merely to make the interface feel busy.
- Animations that loop or run while the user types animate only `transform` or `opacity`. Chromium runs those on the compositor; any other property (`background-position`, `mask-position`, `width`, `top`, `box-shadow`, color) restyles and repaints the element on the main thread every frame and delays input. `will-change` does not change that.
- For a light sweep across text, copy `.sidebar-working-shimmer` in `styles.css`: a masked copy of the text moved with `transform`. Do not add new uses of `.chat-working-shimmer`, which animates `background-position`.
- Check a new looping animation in a DevTools performance trace: while the page is otherwise idle it should show no Recalculate Style or Paint on every frame.
- Respect reduced-motion preferences: remove nonessential transforms and reduce transitions to immediate state changes.

## 11. Platform and responsive behavior

- **macOS:** maintain traffic-light clearance and the fixed titlebar navigation cluster. Page and session headers are the drag region; controls inside them opt out.
- **Windows/Linux:** each page renders its own header inside the center panel; preserve the Windows titlebar and Linux native frame and collapsed-sidebar inset.
- **Narrow center panels:** compact secondary actions, then inspector content, before hiding the task itself.
- **Sidebar:** may collapse to its icon rail or an overlay; every icon must remain labeled through tooltip and accessible name.
- **Inspector:** collapses to zero without reflowing the active terminal/chat into an unusable transient width.
- **Keyboard:** every action that is visible on hover must be reachable by focus; shortcuts must respect the current route and never trigger a surprising cross-surface navigation.

## 12. Accessibility and resilience

- Meet contrast requirements in both dark and light themes; test real token pairs rather than assumed hex values.
- Visible focus rings use the semantic focus/ring token and are never removed for mouse-centric aesthetics.
- Communicate loading, error, offline, empty, and permission states explicitly.
- Preserve text alternatives for icons, provider avatars, status glyphs, and action-only buttons.
- Do not infer that a session is dead from an absent or failed runtime probe; the UI must communicate uncertainty accurately.
- Preserve spatial continuity while data streams: avoid flicker, sudden reorder, and broad skeleton replacement for a small local update.

### Interaction lifecycle to design and test

For every approved surface, design the full lifecycle rather than only the happy-path screenshot:

| Moment | Required question |
| --- | --- |
| Arrive | Is the purpose and next action clear without tutorial copy? |
| Leave untouched | Is there a calm, complete default state with no fake urgency? |
| Begin | Does focus move predictably and does the control state make the pending decision obvious? |
| Active / submitting | Is progress local, truthful, and free of layout shift or duplicate submit affordances? |
| Finish | Does success move the user forward naturally; does failure explain the actionable next step in place? |
| Interrupt | Do Escape, close, navigation, lost focus, daemon/network failure, disabled actions, and changed project/session state preserve user work and restore a predictable focus target? |

Test meaningful variants: dark/light theme, expanded/collapsed sidebar, long project or task text, keyboard-only use, narrow central pane, loading/error/empty state, and a state change arriving while the surface is open.

## 13. Explicit anti-patterns

Reject these patterns in renderer work unless a specific exception is approved:

- Generic SaaS hero/feature-grid language inside the application shell.
- Decorative gradients, glows, glass (except the Cmd+K, archive, keyboard shortcuts and cloud New task surfaces defined above), blobs, textures, or ornamental shadows.
- ALL CAPS labels, uppercase tracking used as decoration, or mono used to make ordinary prose look technical.
- A rainbow of status colors, decorative accent borders, or color-only meaning.
- Oversized avatars or icons that compete with task names and state.
- Large empty padding that lowers operational density without aiding comprehension.
- Uniform rounded cards separated by gaps when a shared container with dividers better expresses a list.
- A border around every row, field, option, card, and nested panel; stacks of outlined containers; or a drop shadow on permanent content.
- Repeated labels, helper paragraphs, captions, or subtext that merely restate an obvious control or choice.
- A new button, select, tooltip, menu, dialog, or icon treatment when the matching shared primitive already exists.
- Repeated metric tiles when one table, timeline, or state glyph is clearer.
- Tiny low-contrast explanatory copy that conceals an important system state.
- Fake terminal screenshots, fake progress, or generic “AI” illustration.
- Moving controls on hover, layout shifts on data refresh, or shortcut behavior that changes routes unexpectedly.

## 14. Implementation rules

- Start with existing renderer components, shadcn primitives, semantic tokens, and nearby patterns.
- Do not create a parallel token system, raw inline color palette, or one-off global style for a single screen.
- Keep visual behavior in the renderer; daemon facts and lifecycle logic remain in the backend.
- For a new named token, prove that existing semantic roles cannot express the need. Add it to `frontend/src/styles/tokens.css`, then expose it through `styles.css` only when Tailwind/component usage requires it.
- For visual changes, test dark and light themes, compact sidebar, narrow center panel, keyboard focus, disabled/loading/error states, and at least one screen with real long project/session names.

## 15. Design QA checklist

Before calling a visual change done, verify:

1. Does the reader see the active task and next useful action before secondary metadata?
2. Is every color semantic and every status truthful?
3. Did we reuse existing tokens and primitives?
4. Is every word sentence case, necessary, and at the right point in the decision—not a label or subtext duplicate?
5. Did we remove default borders/shadows and then add back only the structural ones this surface genuinely needs?
6. Are peer choices a shared list with dividers rather than spaced, individually bordered cards?
7. Are dense lists grouped and scan-friendly without becoming cramped? Are project rows compact enough for an all-day sidebar?
8. Does focus work without hover? Does reduced motion remain coherent? Are icon-only actions named by accessible label and, where needed, tooltip?
9. Does the change hold on dark/light themes, all desktop platforms, compact sidebar, narrow center width, long text, and loading/error/empty states?
10. Did we avoid introducing a generic dashboard/card-grid pattern where AO already has a stronger operational model?

### Review outcome

Approve only when the answer to every applicable check is yes. Otherwise classify the finding so the next step is concrete:

- **Blocker:** creates misleading operational state, inaccessible action/focus, unsafe destructive affordance, or a new one-off primitive.
- **Must fix:** violates an explicit visual rule: heavy/individual borders, gradient, permanent decorative shadow, ALL CAPS label, noisy helper copy, or duplicated component treatment.
- **Follow-up migration:** a legacy surface outside this reference boundary that should be aligned later; record it without using it to lower the standard for this change.

## Decisions log

| Date | Decision | Rationale |
| --- | --- | --- |
| 2026-09-03 | Dark-first, token-led, compact operational UI | Matches AO's long-running desktop workflow and renderer source of truth. |
| 2026-09-03 | Geist/Geist Mono remain the typographic system | They are bundled, legible at dense sizes, and already define renderer hierarchy. |
| 2026-10-09 | macOS uses SF Pro / SF Mono; Geist stays the bundled default elsewhere | System faces match native macOS chrome and get optical sizing for free. |
| 2026-09-03 | Color is reserved for semantics and active focus | Parallel-agent supervision depends on fast, trustworthy scanning. |
| 2026-09-03 | Shared list containers with dividers are preferred over spaced sibling cards | Better density and clearer grouping for projects and sessions. |
| 2026-09-03 | Existing platform shell behavior is part of the design system | macOS traffic lights, Windows titlebar, and collapsible inspector are product behavior, not incidental CSS. |
| 2026-09-03 | The approved reference set is intentionally narrow | AO is mid-migration; unfinished screens must not become accidental design authority. |
| 2026-09-03 | Sentence case and concise decision-relevant copy are mandatory | The interface should carry operational clarity through hierarchy and state, not verbose explanation or technical-looking labels. |
| 2026-09-03 | Borders and shadows are structural/elevational exceptions | The future UI favors one composed surface, shared lists, quiet dividers, and stable hierarchy over a field of outlined cards. |
| 2026-09-04 | Settings language follows the user's task, not internal architecture | “Agents” describes installation/setup and “Accounts” describes sign-in/account management more clearly than “Harness” or “Subscriptions”. |
| 2026-09-04 | Installed agent rows use a terminal, compact state | A disabled Installed button is clearer than a detached check icon; stale details must not make a completed installation look actionable. |
| 2026-09-04 | Only trustworthy user-facing data belongs below an agent name | The model catalog's `binaryVersion` is an internal cache fingerprint, so it must not be presented as a CLI version. |
| 2026-09-16 | Home: quiet Star-us link; 2×2 action grid with standalone in-grid; recent rows use NavRowHighlight | Rejected accent CTAs, Connect Mobile on home, and flat hover washes — keep home minimal and aligned with sidebar row chrome. |
| 2026-09-16 | Brand mark clicks to home with no hover/focus fill | Separate home affordance and sidebar focus wash on the brand were rejected. |
| 2026-09-16 | Resize grips: fixed 80vh hover pill on center-pane border; clamp to panel min/max ∩ CSS max-width | Rejected always-on/`::after`/inset grips and unclamped pointer-following (inspector flew past both limits). |
| 2026-10-08 | Resize grips: replaced the 80vh pill with a hover-only 2px line on the edge that fades out at both ends | The pill (including active/click state and cursor-following variants) looked bad; JS border tracking removed. |
| 2026-10-09 | Home: with Developer Mode and Cloud on, Clone to the cloud replaces the standalone cell; card labels use verb + source; cards rest on `bg-card` and hover to `bg-accent`; recent rows sit under the grid with no heading of their own, one 40px line each (no path), hover pill on `bg-card` | A fifth full-width row broke the 2×2 grid; the old translucent hover made cards darker instead of lifting them; the separate recent-projects title and two-line rows made home taller than it needs to be. |
| 2026-10-14 | Installed agent rows show muted "Installed" text; install is one ghost "Install · <method>" with a borderless chevron menu | A disabled filled button read as a control, and the bordered split pill broke the settings rule that only inputs, selects and switches carry an edge or fill. Supersedes the 2026-09-04 disabled-button row. |
| 2026-10-14 | Settings cards: no outline, filled background groups them, hairline dividers between items, rows fit their content with 10px vertical padding | The person asked for borders only between items, not around containers. Rows sit 16px in from the card edge and the page title and section headings follow that inset. |
| 2026-10-15 | New Task is a page, not a modal (cloud projects keep the dialog for now): the session's own chat with no session yet. An empty header-height strip (window drag on macOS) holds the session header's place, the empty chat centers in the window, the agent sits at the top of the model menu, and the project is the only control in a tray hung under the composer. Sending keeps everything in place with no composer shimmer; the composer stays usable for queued follow-ups while the session sets up, and the session header slides into the strip. Welcome sample prompts are a centered row of bordered pill chips with short labels | The modal hid the chat the task becomes, and every handoff moved the composer; the chips are an intentional pill exception, read as suggestions rather than list rows. |
| 2026-11-01 | Add Project: Local/Cloud is a first step of two tiles, and the sources are a 2×2 grid of the same borderless tiles | Cloud sat in the same list as local sources, mixing "where agents run" with "where the code comes from"; tiles in both steps keep the flow consistent with Home. |
| 2026-11-04 | One `Button` for every action, `Pressable` for rows/cards/tabs; ghost buttons use the growing hover pill; no press scale anywhere | The person disliked the tap-scale and found ~280 raw buttons and ~200 variant-restyling overrides; the sidebar's hover pill is the ghost interaction they want everywhere. |
| 2026-11-05 | Every settled chat turn opens with "Worked for <time>": the fold, with a chevron, when the turn has steps; plain text when it went straight to its answer. The time never repeats on the action row. As a turn settles nothing in view jumps: "Worked for" fades into the row reserved under the prompt, the reply slides up into the room its steps left, and the live row fades where it was | The person wanted the time on every reply, and the time moved between the top of some turns and the action row of others; the settle handover dipped the whole chat and glided it back. |
| 2026-11-08 | Sidebar updates are one 36px filled row above the footer (no outline or shadow): what is happening ("Update available", "Downloading update", "Ready to install", "Update failed") ending in the update icon, an arrow in a brand-blue circle. The whole row is the button that does the next thing (download, restart, retry), and hovering it steps the fill up a shade instantly (no fade, no growing pill inside an already filled strip); a download in progress is not pressable. Once a download starts the same circle fills with its progress, and when ready it is a solid brand-blue disc with the restart arrow cut out (never a circular icon inside a ring); a failed update is the same disc in the destructive red. No dismiss control and no separate button. "Update available" is plain text with the version (one "v", nightlies cut to their base) beside it in small dimmed text, and no hover card; and release notes live in Settings → Updates and the restart dialog. A failure's reason is in the row's tooltip. Downloads never show a percentage. Failing update checks never reach the sidebar; only a failed download or install does | The team found the orange "Update check failed" card loud for something nobody can act on, the grey "Restart to update" slab read as disabled, the percentage was noise, and the footer stacked up to five rows. An icon whose circle becomes the progress keeps one shape from Update to Restart. |
| 2026-11-10 | The board's archive is a searchable modal of session cards in the Cmd+K surface, opened from a quiet Archive button under the lanes | The inline archive could not be searched and crowded the board. Compact palette-style rows were tried and rejected: the person wants the archived cards themselves, only inside the modal. |
| 2026-11-13 | The archive's entry points (board button, sidebar project menu, Cmd+K) are labelled Archived sessions, not Archive | A bare Archive beside a project's other actions read as the verb, archiving the whole project. A noun names the place; Archive stays the verb for one session. |
| 2026-11-17 | The fleet overview is a quiet expandable project → machine → session tree, rendered as compact shared-list rows with indentation, status text, and rollups on ancestors; it is not a node-card canvas. Cross-machine relationship lines remain a later enhancement over stable tree identities. | A dense list fits the existing shell, keeps unreachable machines and human-attention branches scannable, and supports keyboard navigation and narrow windows without inventing a second dashboard. Stable identities let feature 10 add trusted cross-machine edges without this view guessing that same-named projects are related. |
| 2026-11-18 | A cross-machine spawn edge draws the child nested under its parent's row, in the parent's machine branch, with muted "On <machine>" status text; a child whose parent's machine is unknown or not connected stays a root in its own branch with muted "Parent on an unknown machine" or "Parent's machine not connected" text. Edges resolve only by exact (machine, session) address. No connector graphics or extra chips. | Nesting is the tree's existing relationship line, so the edge needs no second visual language; the status-text slot already carries lineage state. Cached rows from a disconnected machine may be stale, so edges are not drawn into them, and a bare session ID can collide across machines. |
| 2026-11-18 | Looping animations animate only `transform` or `opacity`; working sidebar titles sweep a masked copy of the title with `transform` | The old `background-position` sweep repainted every working row each frame and delayed typing while replies streamed (ADEMark A8 median 50.1 to 35.4 ms). |
| 2026-11-18 | The sidebar update row carries no brand blue. Available and downloading keep the arrow in a ring, drawn in the foreground colour, with the ring as download progress. When a build is ready the row reads "Update ready" and ends in a small "Restart" label on the `primary` button surface; a failed update ends in "Retry" on the `secondary` surface, with the icon in the destructive red. The whole row is the button. The status can wrap to keep the full text visible alongside the action. Supersedes the brand-blue ring and discs of 2026-11-08 | The solid brand-blue Ready disc read as off-brand next to the neutral shell, and an icon alone did not say that pressing restarts the app. |
| 2026-11-19 | Decision sync freshness lives in the Decisions page footer as one muted line: "Decisions on this computer only · Link machines in Settings › Remote hosts" with no links, otherwise "In sync with <machines>" and "<machine> last synced <time>" joined by " · ". Problems (revoked, needs a newer Orchestrator, not answering, shared identity, clock ahead) come first in review/caution text. A call owned by another machine says "Not delivered yet · waiting for <machine>" (or "… <machine> last heard <time>" when stale) on its card, and "On <machine>. Answers reach it when it syncs." under the panel heading. Each saved host in Settings › Remote hosts gets one "Sync decisions" switch row with the peer's state as muted text beneath; a host never connected shows the switch disabled with why. | Freshness is a property of the whole ledger, so it belongs to the page, not to each card; color is kept for states the person must act on. The switch sits with the saved host it uses, so linking never asks for a credential twice. |
| 2026-11-19 | Sidebar activity carries colour: the working spinner is blue, the working title sweep is tinted blue at low strength, the unread dot stays filled grey, and a collapsed project keeps its icon with the orchestrator button's corner dot for working and unopened finished turns (the red attention alert still replaces it) | Working and finished turns were both grey, so a long list had to be read row by row; the board already used the working blue. A green unread dot was tried and dropped: it competed with ready-to-merge green and made every changed row loud. Swapping a project's avatar for a spinner or dot hid which project it was; the corner dot already means "new reply" on the orchestrator button. |
| 2026-11-20 | The Decisions board keeps its grid (state columns, project bands, stream rows) and adds: streams fold as well as projects; a folded project or stream shows its count in each state column; a project or stream starts folded only while nothing in it is open, and the person's own folds are saved. Expand all and Collapse all are two quiet icon buttons in the page top bar, beside search. A card draws the call's title alone, up to two lines; who raised it and how it stands are in its accessible name, the call panel, and a tooltip that opens on keyboard focus as well as hover (the shared `Tooltip`, never a native `title`), so arrowing through the board shows them. That tooltip sets `passEscape`: it closes on Escape without claiming the key, so one press still closes the open call from a card, the panel or the search field, whichever has focus. Two things stay on the card: the outside-policy and changed-after-close glyphs, and one muted line when an answer has not reached a session ("Not delivered yet · waiting for <machine>", "No session to carry this out"). A stream's Done cell shows its three newest cards, then a quiet "N more"; the selected card is always drawn, wherever it sits. The selected call's project and stream never fold on their own, so a live update cannot take the card, or keyboard focus, out from under an open panel. | The person compared eight layouts on their real ledger, where Done calls far outnumbered open ones, and chose the board over list, navigator and inline-answer concepts: folded, the counts read at a glance; open, title-only cards keep a busy stream on one screen. Done is capped because it outgrows every other state. The undelivered line stays because it is a problem the person may need to act on; it narrows the 2026-11-19 rule from every remote call's card to the ones still waiting. |
| 2026-11-22 | Filled buttons keep `--radius-md` corners (in step with the window radius) and use an edge 13% darker than the fill, a 12% top highlight, an 8% bottom shade and a 1% outer shadow; selected tab pills share the bevel. The Orchestrate accent is one mid-tone blue, `#338ad3`, with white text in dark and light. Small text in the accent (links, inline code, skill tokens, file-status letters) uses `--color-brand-logo-text` (`#66a4de` dark, `#2f6da4` light). Supersedes the pastel `#79b0dc` dark and navy `#304c83` light accents | Tuned in the button lab across all themes. One accent in both modes reads as one brand; the fill is too dark for small text, so text gets its own shade that clears 4.5:1. |
| 2026-11-23 | The Decisions page has a list beside its board: All projects, then each project with its streams underneath. Choosing a row narrows the board to that project or stream, and the choice lives in the URL (`?project=`, `?stream=`). A chosen project is drawn without its band header, since the list already names it, and the state columns count only what is shown. Rows are a quiet tree like Fleet's: compact shared-list rows, one tab stop, arrow keys, a chevron that folds a project's streams without choosing it. Each row ends in one number: how many of its calls need the person (the needs-you dot and colour), or otherwise how many are still open (muted, no dot), or nothing. A project's streams start folded away only while nothing in it is open; folds and whether the list is hidden are saved. One quiet top-bar icon button hides and shows the list. It leaves with the board during a search, and a pane too narrow for both keeps the board. While the list is not showing and the board is narrowed, one pill chip above the board names the project or stream and clears it (the shared `FilterChip`); where the list has room the list says it and the chip is absent. | The person chose this over the board alone because going through projects in a side list is familiar. The list is inside the page, not the app sidebar: the sidebar opens a project, while this only narrows one page, and it needs a stream level the sidebar does not have. It costs width beside the sidebar and the call panel, so it hides on request and gives way first when space is short. |
| 2026-11-23 | A decision can be kept open as a tab on the Decisions page. Viewing a call still opens it beside the board, where the next one replaces it; Keep open in that panel's header, a double-click on its card, or Shift and Enter on it, adds it to a tab strip under the top bar. The strip appears only while something is kept: Board first, then one tab per decision (state dot, title, a close ✕ over the title's end, shown for the tab in view and on hover or focus otherwise). A decision's tab fills the page with it in one readable column; the board's tab brings the board back as it was left. Arrow keys move along the strip without choosing, Enter chooses, Delete closes. The board's tab stays put and the decisions' tabs scroll sideways once there are more than fit, with no scrollbar; a focused tab and the tab in view scroll into sight. Closing a tab moves focus to the tab before it, and closing the last one returns focus to that decision's card. Kept tabs are saved on this computer, at most twelve; the URL carries only which one is showing (`?tab=`). A kept call's card has the stronger edge. Each open decision is one live view moved between those two places, so what was typed survives Keep open and any change of tab, and closing a tab that holds unsent text asks first, also when the same decision is beside the board, where confirming closes that panel too. Escape does nothing on a decision's tab. | The person wanted several decisions up at once and found a strip inside the side panel unreadable past three tabs; across the top it shares the page's width and matches the session tabs. Tabs are not in the URL because a link, the bell or leaving the page would silently drop them. One live view, not one per place, because the call's forms hold their text locally and a second copy or a rebuilt one would lose it. |
| 2026-11-23 | A stream's "N more" on the Decisions board opens Done decisions: the board's done calls as one searchable grid of cards, newest first, in the Cmd+K surface at the Archived sessions size, never in place on the board. It follows that archive's contract: the search field keeps focus and points at the selected card (a combobox over a grid), the arrow keys move one selection through the grid as laid out (Left/Right one card, Up/Down one row in the same column, Home/End, PageUp/PageDown), the pointer takes it only when it moves, the selected card gets the hover fill and a `border-strong` edge with no fade, Enter or a click opens the decision beside the board and closes the modal, and the footer carries the key hints. The selection is held by decision from the first highlighted card on, so one finishing while the modal is open cannot move it; Shift with an arrow, Home or End stays text editing in the field. Closing returns focus to the button that opened it, or to the chosen card when that button is gone. A choice outside what the board is narrowed to widens the board to every project, so the chosen card is on it. A card shows the title, the pick, the outcome (up to three lines), then the project and stream with the finished time at its end. It opens narrowed to the stream it came from; one pill chip says so and widens it to every stream (it stays even when that stream's last done decision leaves the board), beside a muted "Last 7 days". It holds only what the board holds; older and closed calls stay in the page's search. | Done outgrows every other state, and a cell that expanded in place pushed the rest of the board away and could not be searched. The sessions archive already solved the same problem, so the same surface and keys mean one thing to learn. It is built from that archive's shared pieces (`CommandDialog`, the grid-navigation helpers) rather than by restructuring the sessions modal; a shared shell for both remains a targeted migration. |
| 2026-11-23 | Under Interface v2 (see the 2026-11-24 row), expanded project sessions hang off a tree rail: a 1.5px spine at 15% of the muted text colour under the project icon, an 8px arm into each row's centre, a rounded elbow into the last child, and each row's pill starting 2px after its arm | Requested so a project's sessions read as its children at a glance. The list paints the spine once and each row its own arm, so the spine stays whole while a row is dragged and nothing animates (no layout animation in the sidebar, #8859). |
| 2026-11-23 | Onboarding actions are the shared `Button` at its own sizes in one row under each step: Back (`quiet`, icon and label) at the start, then a way past the step (`ghost`: Skip, Skip setup) and the primary last. No custom arrow tile or enlarged buttons. The welcome page says what Orchestrator is in its opening line and narrates the preview as three numbered steps on a thin rail, the playing step's number filled and the others dimmed (chosen from five copy directions). After setup there is no guided tour: Home opens with Add Project over it, and a new project lands on its orchestrator's chat, which asks for the project's first task with orchestration sample tasks | The oversized arrow button broke consistency, Sign in's "Or continue without an account" sentence under the button read as awkward, and the team wants the app to make the first project and task obvious without a guide |
| 2026-11-24 | A project's Fleet tab is the fleet overview tree scoped to that project on that machine: the same rows, icons, roll-ups, folding and keys, starting at the machine row (the page already names the project), with the machine and its top sessions open and deeper large branches folded. The scope is the exact project ID and machine; the tree is still built from the whole fleet, so a child spawned on another machine stays nested under its parent ("On <machine>"), and a session of this project whose parent is elsewhere is drawn as a root here with muted "Spawned by <parent>" status text. On both Fleet surfaces a click or Space picks a session and unfolds its details (work, PRs, recorded communication, Open session) directly under its row, aligned with its title, on a filled block with no border; picking it again, Escape or a pick elsewhere folds it. Enter or a double-click opens the session. There is no side panel and no explanatory subtitle. | The person compared a side panel that opens on a pick, an always-on side panel, details under the row, and a panel on the project tab only, as clickable mockups on their real fleet, and chose details under the row: the roll-ups keep the full width and the details sit next to the session they describe. One tree for both surfaces keeps lineage, roll-ups and keyboard behaviour from drifting. Adopted roots keep a project's own sessions visible on its tab when their parent runs on another machine. |
| 2026-11-24 | A workspace file the chat can open, and a file @-mentioned in a sent message, shows its Files-tree icon (Pierre Trees' complete set, in the tree's colours) on a faint wash of the accent (`--color-chat-file-bg`) with a pale shade of the accent as text (`--color-chat-file-text`), both mixed from the theme's accent so a named theme recolours them, and 2px of margin on each side. Code names and paths not in the workspace keep the plain inline-code chip, and hover stays as before | Every path, function name and missing file looked like the same blue chip, so nothing showed what opens. Reusing the tree's icons makes a file look the same in chat and in Files |
| 2026-11-24 | A decision's view links what its text names and shows what the call rests on. In its context and outcome, another call becomes a chip with its state dot and title, a file in a session's artifacts a chip with its icon and file name, a session id a chip with the session icon, and a pull request the chat's chip with its live state; each has the same hover card as in chat and opens in place (the call on the Decisions page, the file in that session's Artifacts, the session, the PR in the system browser). Only names that match a real call, artifact, session or linked PR become links; the writer's words stay as written. "Raised by" sits under the state line with the raising session as a link and its state in a word ("Working", "Ended", "Connect to <machine> to open this session."), then the machine, and an "Under" line with the managers above it; it replaces the Open session button and its "Checking session…". Every session in History is a link, and a machine is named from sync status instead of its id. A "Supporting material" list follows the answer form beside the board: earlier and later decisions (what you chose, your note, the outcome), the cited files (expanding in place to the hover card's preview, with Open), pull requests with their state, and the call's other links; a group with nothing in it is not drawn. On a decision's own tab the list moves to a right-hand column when the page is at least 56rem wide (`@4xl`), and History becomes a timeline: a hairline with one dot per entry. Both layouts render the same elements in the same order, so moving between them never rebuilds the answer form. Supersedes the "one readable column" part of 2026-11-23. | The person compared three mockups on their real ledger and chose supporting material beside the board, with provenance or supporting material on a full-page tab; they singled out the timeline. Context that names an earlier call, a file and a PR as plain text made them leave the view to decide. Later decisions are found by searching for the call's id and kept only when their text names it. Who searched for or reused a call is not recorded yet; that needs a new ledger entry and is left out. |
| 2026-11-24 | **Interface v2** (Developer mode preview, off by default; Settings > General). Under `html[data-new-desktop-ui]` (`styles.css`, last block): the dark centre panel is darker than the sidebar and frame (a 15% black plate when translucent; opaque swaps the theme's page and sidebar colours, so the frame takes the page colour and the panel the sidebar colour); the translucent shell tint is 5 points more opaque (75%, 77% light); in translucent dark, menus and popovers lift 6% toward white so they stay above the darker centre; the centre panel edge is 30% of the strong hairline (15% with the sidebar closed), and in dark a 3% text tint (2% with the sidebar closed) so it reads a step lighter than the frame; selected tabs and dropdown triggers are flat (triggers keep a 2% text-tint edge in light and none in dark, where any edge adds up with the tinted face into a ring; in dark a trigger's face brightens 6% toward white on hover and 10% while pressed or open, where light deepens it), and a selected tab does not change on hover; the composer has an 18px corner (`--radius-chat-composer`, 20px with the flag off) and 10px of padding on every side (12px with the flag off), and its add, dictate and send buttons and its pickers take its radius less that padding (8px), so their corners run concentric with its own; the user's message bubble tightens by 1px to 9px above and below and 11px at the sides (10px and 12px with the flag off); sidebar row actions keep their hover fill, with corners at the row's radius less their 4px inset (6px) and 14px icons; hovers are instant and nothing fades, except a menu or popover opening, which scales 0.96 to 1 over 160ms on `cubic-bezier(0.16, 1, 0.3, 1)`, opaque throughout; primary, accent and destructive buttons are the Radix Themes classic button (primary as its high-contrast form, edge drawn as an inset ring, no border) with a thinner edge (the inner face 1px in, 0.5px in dark, and 0.5px outer rings), while secondary and other filled buttons are flat with a 4% text-tint edge; buttons, inputs, select triggers, top-bar tab pills and split buttons take the centre panel's corner radius (`--radius-control` = `--radius-center-panel`); in dark the chat composer has a 6% text-tint hairline, and with the New Chat project tray under it the two share one outline (the composer's bottom edge breaks over the tray, whose sides flow out through 6px fillets); on a page with no top bar (new chat) the panel keeps the floating frame with its top at the window inset, so toggling the sidebar slides the top edge between the inset and the bar's band with the sidebar; the sidebar's slide and everything that follows it use one 450ms drawer ease-out, `cubic-bezier(0.32, 0.72, 0, 1)` (`SHELL_PANEL_DRAWER`, CSS `--ease-shell-panel`); collapsing the sidebar leaves a 48px rail of the nav buttons (Search, Automations, Artifacts, Usage as 32px squares with 16px icons, account, mobile and settings at the foot, 12px from the window's left and bottom edges): the sidebar keeps its layout and is clipped to the rail on the same curve, each nav pill narrows to a square around its unmoving icon as its label fades, and the project and session lists fade out; the Settings nav collapses to the same rail with a Back icon at the foot; page titles slide with the sidebar from their open inset to just past the titlebar cluster; on macOS the window edge spacing grows 2px (centre panel inset 8px so its radius drops to 10px, sidebars 2px further in, traffic lights 2px right) while the top bar keeps its 50px height with 32px controls (8.5px above and below), the sidebar's first row starts on the centre panel's top line, and the panel's top edge slides only on a sidebar toggle, never on a page change; nested chat lists (an open tool-call group, related-call subgroups, a subagent's steps, background updates) hang off the sidebar's tree rail, with each arm on its row's header line; overlays nest their corners by R = r + d (an outer corner is the inner corner plus the gap): rows, highlights and search fields keep 8px, so a menu, select or option menu panel (1px edge, 4px padding) takes 13px and Cmd+K (rows 7px in) 15px, and a segmented switch inside one takes its track's radius less its padding; selects, option menus, popovers, hover cards and Cmd+K share the menus' 5% edge, select rows are menu rows (28px, full-strength labels, 12% highlight) and Cmd+K's highlight is 12%; settings triggers, inspector and board fields and settings groups take the control radius, with triggers 28px tall (the composer's pickers keep the composer's concentric size); in dark, settings group dividers are 5%, chat blocks (code, tables, tool output, plans, docks) take the composer's 6% hairline with a 3% table header, and board cards keep a 4% edge, brighten to 8% under the pointer and never shrink on press; switches are flat, and in dark brighten under the pointer and while pressed. With the flag off the rules above stand unchanged | Requested as one previewable look before it becomes the default. Kept as CSS under one attribute so turning it off is exactly the current UI. |
| 2026-11-24 | The Device tab draws the live device inside a hardware frame: a graphite titanium rim like Space Black (a conic light-and-dark sweep with a dark outer edge and a lit inner edge), a black glass bezel, metal side buttons and a soft shadow under the device. The metal is the same in both themes. This is the one place gradients and a permanent shadow are allowed; they stay on the frame and never cover the live screen | A picture of hardware only reads as a device when it looks like metal; the flat black frame vanished on the dark canvas and the flat grey band looked unfinished. |
| 2026-11-24 | Onboarding ends with "How should agents finish their work?": archive chats when their PR merges, review every PR (with the reviewer agent), and work on assigned issues (only when issue intake is available), as rows of the Tools step's list with switches, plus one muted note. The choices become each new project's config. The preview plays the PRs' trips through CI and review on a loop | Gives new users the finishing defaults up front without a settings page, in the same row list and drawing as the rest of onboarding |
| 2026-11-25 | A sidebar row, a collapsed project and Cmd+K show a session waiting on the user as a bare amber question mark (no circle); the red alert stays for CI failing, merge conflicts and changes requested | The red alert for an agent's question read as an error. `--color-status-needs-you` is almost the same red as `--destructive` in dark, so the question takes the review amber (a person's turn), and the question mark keeps it apart from the review alert. |
| 2026-11-25 | Onboarding's last page becomes "What new projects start with" choices under "How should agents finish their work?": a "Default agent" row with an agent picker (the Add Project sheet's agent menu rows; one agent for the orchestrator and workers, which project settings can split), then switch rows for review, "Fix failing checks and merge conflicts", "Fix review comments", archive on merge and assigned issues, replacing the muted note. Sign in is titled "Continue with an account" and moves on by itself once signed in. Tools lists a few harnesses; "N more harnesses" opens the rest in a dialog over the page, so Tools never scrolls a list inside a list | Picking which agent runs new projects is a choice even on a machine that is already set up, without adding a page; the auto-fix behaviours should be switches, not a statement; a signed-in page with nothing left to do should not wait for a click; two scrollbars, and rows drawn over the actions on macOS, came from the nested list scroller |
| 2026-11-26 | Interface v2 menus: compact 28px rows (20px line, 4px padding) in `--foreground`, no leading icons in action menus (words only; a submenu's chevron stays, in the label's colour; an app's logo stays, on "Open in" and its apps, and a menu listing apps keeps every row's icon so its labels line up; option menus keep their logos), destructive rows red; the highlighted row and an open submenu's row take a 12% foreground fill, and a highlighted destructive row takes a 22% red fill with its label lightened a quarter toward the foreground; the menu panel's 1px edge is a 5% foreground hairline; key hints sit at the right edge in the label's size, muted; dividers inset 8px at a quieter tint. A menu row may take one letter that runs it while the menu is open (Rename R, Pin P, Copy path C, Fork F, Open PR O, Copy branch B, Archive A in the session menu; New task N, Open orchestrator O, Open dashboard D, Copy path C, Pin P, Project settings S in the project menu). A row that removes or deletes a project never takes a letter. Overlays open on their final contents: their data is read on hover-rest, press or focus of the trigger, never after opening | Muted labels on the dark menu surface were hard to read, and 31.5px rows set every label after the first on a half pixel, blurring it. The session menu opened on a "Preparing workspace" row that swapped to "Open in" once its lookup returned. |
| 2026-11-26 | Interface v2 fields share one recipe (`styles.css`, end of the v2 block): the input fill, a 3% edge (`--color-border-settings-input`), the control corner and 13px text, with focus turning the edge to a 55% ring tint. Shapes: field 32px (forms, every `SelectTrigger`, which is flat rather than raised), compact and search 28px (in a top bar, the bar's 32px), text area with 8px block padding, and inline edit (no box at rest, the field focus ring when editing). The shared `Input`, `SelectTrigger`, settings, inspector and menu-search fields take it by default; a self-styled field opts in with `data-field` set to `field`, `compact`, `search`, `textarea` or `inline` (`none` opts out), and one that pins its own corner reads `--field-radius`. The recipe uses zero-specificity selectors, so a caller's own utility still wins; the chat composer and the browser address bar keep their own look. Every `Select` opens as the option menu (`ui/select.tsx` draws `OptionMenu`'s panel, rows and label, anchored under the field and sized to its entries, no scroll arrows), at any flag setting | Fields had 8 heights, 4 corners and 4 fills across 120 call sites, and dropdowns drew as raised buttons beside flat inputs of another height. |
| 2026-11-26 | In Developer Mode, a PR's review comments and failing CI draw in chat as one right-aligned 12px muted line per PR, on the side the user's own messages sit, with no box or border: "3 comments from [avatars] coderabbitai on #9120", "and ✕ 2 failing checks" when CI failed too. Up to three 16px avatars (people before bots, bots as rounded squares, as in the Reviews tab) sit 2px apart without overlap, with "+N" for the rest; one or two reviewers are named, more are counted. While the agent works the line ends in "after this turn", and comments that keep arriving update its counts in place; once sent, the same line keeps its place and ends in the newest time among its messages: a review comment's forge time, or for a CI failure, which carries no forge time, when AO delivered it. Clicking anywhere on the row opens every comment on one shared surface (avatar, reviewer, file, then the comment at 13px, hairline dividers between), then the failing checks. Changes requested and merge conflicts keep their left-aligned PR row. Outside Developer Mode, chat keeps the left-aligned PR row for all four, one per queued message | Queued review comments stacked one identical row per comment under the working row (each mid-turn comment is its own queued turn, so #9063's burst merge never saw them together). A quiet line that does not move on pickup was picked from four prototyped options; right-aligned after trying centered, since it reads as input waiting for the agent. Behind Developer Mode while it is tried. Avatars do not overlap because no ring colour matches the chat panel under every theme and Interface v2. |
| 2026-11-27 | Comments and mentions in a shared Cloud session: a message that tags people draws as the user's bubble shape (`CHAT_BUBBLE_SHAPE`: the chat's `rounded-lg`, and in the timeline the bubble's own text size, line height and Interface v2 padding through `.chat-bubble`) with only a dashed `foreground/25` edge and no fill, the same for everyone; a commented passage takes `--color-comment-highlight`, `--color-comment-highlight-strong` while its thread is open, and a quote's edge `--color-comment-quote-edge` (yellow, with light values deepened and checked against the canvas, see `tokens.css`); opening a mention and "Jump to message" share one flash, a background tint (`--color-accent-weak`) that fades back to the message's own surface over 1.6s (`[data-chat-flash]`, `lib/chat-flash.ts`), with a 1px accent outline instead under reduced motion; a team in an inline chip or the @ menu is `TeamTile` `xs` (16px, `rounded-xs`, the nano type step) | A tagged message must read as a message, not a card, and stay distinct from a queued one; comment tints need their own hue because the accent already means selection and focus; a ring or glow on permanent content is against the no-glow rule. |
| 2026-12-01 | Interface v2 dialogs share one frame (`styles.css`, end of the v2 block): a 14px corner, the menus' 5% edge, the menus' lift in translucent dark, one modal shadow, the blurred scrim, and the menus' 160ms 0.96-to-1 open. Text sits 20px from the edges (title 15px semibold, description 13px on a 20px line); the footer's buttons sit 12px in, all 32px with the control corner; Cancel is a flat 5% text tint with no edge that brightens to 12% under the pointer. Confirmations (`data-dialog-layout="confirm"`, 400px) drop the header and footer dividers. The ✕ is a 32px quiet icon button 12px in, drawn only when the dialog has no Cancel. Restart to update is a confirmation: its version and install-on-quit note are one line under the title, the release notes follow with no heading, and a build with no notes shows nothing there. Destructive buttons take the medium weight of primary, so a confirm that turns destructive does not change width | Dialogs drew five corners, three footer button sizes and both a ✕ and Cancel; the person asked for one pipeline that is compact, with less text and no all-caps labels. |
| 2026-12-02 | The keyboard shortcuts list (Cmd+/) is the Cmd+K surface: a search field that finds a shortcut by name, group or keys ("cmd shift b" and "⇧⌘B" match alike), grouped rows with every binding at the row's end as Cmd+K glyphs (macOS chords as one run, ⌘1–9; elsewhere Ctrl+Shift+B), Customize and the close ✕ ending the search bar, and the footer's key hints. Tooltips and search fields for an action with a shortcut show its keys the same way: muted at the end, following custom bindings | The old three-column sheet could not be searched and hid alternative bindings behind a +N pill. Shortcuts are found more often when they look the same wherever an action is named. |
| 2026-12-03 | Interface v2 is on by default in Developer mode: a missing `ao.newDesktopUi` preference counts as on, and only someone who switched it off in Settings > General keeps the current UI. Outside Developer mode nothing changes | Requested so everyone trying Developer mode sees the new look without finding the switch first. |
| 2026-12-04 | In-app nudges (`components/nudges`) are inline and never block: a Cloud chat's plan usage is a strip in the composer's notice slot (neutral at 75% with See usage, the review amber at 90% with Upgrade plan, destructive once the limit is reached, which says when agents resume and cannot be dismissed); the Usage page and Settings > Plans take one filled row with no outline (the settings-card recipe) for the next plan, whose card is then the Recommended one; New chat takes one muted line at the bottom for Try Cloud that never moves the composer; Home takes one filled row under the actions for a paid org whose cloud went quiet. One way out (the ✕), one nudge per screen, and the promotional ones step aside while a cloud suggestion shows | Nudges that interrupt, stack or move the composer would cost the trust the operational UI depends on; reusing the composer notice slot and the settings-card row keeps them in shapes the app already has. |
| 2026-12-05 | Bring-your-own compute follows the Coder flow: an account's own compute connections are choices in Settings > General > Cloud > Default cloud sandbox, beside the Orchestrator VM and Coder, labeled with the connection and its provider ("Team Daytona (Daytona)"); one that cannot run sessions yet is listed disabled. There is no compute picker in the New Task tray, no project compute row, no Create Project "Runs on" choice and no session compute badge. The Orchestrator VM is the name for AO's own cloud machines everywhere a person reads it (it was "Instant") | Decided by the human on 2026-12-05: where sessions run is chosen once per organization, as with Coder, so the New Task tray keeps its single project control. |
| 2026-12-04 | Home and Add Project source labels replace "Clone a repo" with "Import a repo" and "Clone to the cloud" with "New cloud project" | Cloning describes a git implementation detail rather than the user's intent to create or bring in a project; "New cloud project" also aligns Home with the cloud project dialog. |
| 2026-12-07 | The whole-fleet tree is machine → project → session. Each machine is one top row: this computer first, then saved hosts in their saved order, never reordered by state. Its projects sit under it in attention order and sessions nest as before. A machine's connection state is said once, on its row. A machine starts open whatever its size; its projects keep the size default for folding, and a person's folds are saved as before. A project's own Fleet tab is unchanged. Supersedes the project → machine order of 2026-11-17 | Decided by the human on 2026-12-07 from mockups on their real fleet. Each project and machine pair was its own top row, so the machine row under it never held a second machine and the same project appeared once per machine. Sessions run on a machine, so an offline or unpaired machine is now one row. A project on two machines appears under each; merging them needs a trusted rule for when two projects are the same one. |
| 2026-12-07 | A Fleet row counts what is under it only while it is folded. An open machine, project, orchestrator or manager row shows no roll-up, since its sessions are right beneath it; fold it and the state counts, pull request count and failing checks appear. An open session row keeps its own pull requests and failing checks. A row with nothing to open (an empty project) still says so. The accessible name follows what is drawn. This holds on the whole-fleet page and a project's Fleet tab. A saved host with nothing cached keeps its saved place among the machines. Narrows the "rollups on ancestors" of 2026-11-17 | Decided by the human on 2026-12-07 from mockups on their real sessions: every parent row repeated a count of everything under it, so one machine with one orchestrator drew the same numbers three times above the sessions they described. Counts are for what is hidden. |
| 2026-12-07 | A picked Fleet session unfolds its state and work only: title, session id, role and state, who spawned it, branch, pull requests with their checks, artifact count, and Open session. Its recorded reports and messages are not listed in Fleet. A worker's reports are drawn as rows in its orchestrator's chat; in the worker's own chat they are the report commands it ran, and messages sent to it appear there. Whether a report was delivered is not shown anywhere on the desktop. The block reads nothing from a daemon, so it draws the same for a connected and an offline machine. Narrows the "work, PRs, recorded communication, Open session" of 2026-11-24 | Decided by the human on 2026-12-07 from real-app screenshots of three shorter layouts. Each recorded event took about five lines with no cap, so one session with seven events made the block taller than the window (962 px at 1600 × 1000); without them it is 244 px. Showing the newest three, or one line per event, were the alternatives. Asked again once the delivery-state gap was known, the human kept this: on their machine 97 of 7,548 reports in 25 days were undelivered (1.3%), and a per-session history is a weak way to find them. |
| 2026-12-07 | On the Artifacts page, Recently opened appears only when it holds a link someone else shared. A person's own newest files are not listed there on their own: they are already the first cards of Library, which is sorted newest first. With nothing shared, All is the one list with no section headings | Chosen by the human as a quick win from the 2026-12-07 audit. The section mixed opened links with the six most recently updated own files, so with no shared link (always the case in a fork build, which has no Cloud sign-in) the first screen showed the same six files twice. |
| 2026-12-07 | A project board with no sessions yet does not show the "No orchestrator is running for this project." notice. Having no orchestrator is how a new project starts, and the empty state already offers to open one. The notice stays whenever the project has sessions and no orchestrator, where workers have nobody to report to. The empty state keeps its two prominent actions with quiet copies in the top bar, as designed. On the Artifacts page, Recently opened shows whenever a shared link is stored, even if newer own files have pushed it past the section's cap, so its Clear stays reachable | Chosen by the human as a quick win from the 2026-12-07 audit: the warning made a normal first state look like an error. The Artifacts part corrects the 2026-12-07 rule above after its review: keying the section on the visible cards hid a stored link, and its Clear, once newer own files filled the cap. |
| 2026-12-07 | A project board has a Queued lane before the session lanes: the project's backlog on its own machine. Queued tasks are not sessions, so they are rows in one shared list per priority band, never cards. A row shows its start position, up to two lines of the task, its ticket or who added it, and its age, or in review amber "expires in <n>h" in its last day; its menu moves it to the front, changes its priority or removes it after a confirmation. Under the header, "<used> of <limit> slots" opens the sessions the queue started, and a stepper writes the project's limit. Priority is a shape and a word, never a colour. The lane starts folded to a narrow strip only while nothing waits, and the person's own fold is saved per board. A machine that is not connected shows no counts. A project with queued work and no sessions keeps its lanes instead of the empty state. Cloud, scratch and shared projects have no lane | Chosen by the human on 2026-12-07 from clickable mockups of three layouts (all three to be built, each where it fits). The queue was only visible from the command line. A lane puts waiting work beside running work; folding it when empty keeps a board that never queues as it was. |
| 2026-12-07 | A project has a Backlog tab between Board and Fleet, with the waiting count on it: one project's queue in full. The slot line holds the limit stepper and Add a task. Below it: sessions the queue started, with their state; waiting tasks grouped by priority, one row each with position, ticket, task, who added it, age or "expires in <n>h", and move to front beside the row menu; sessions issue intake started, marked as counted apart; and a folded "Ended in the last 7 days" where a failed, expired or removed task can be queued again as it was. The tab is there for a project with no sessions, so the first task can be queued. On the board, a session search that matches nothing keeps the lanes while work is queued, and a project whose lanes show only because work is queued still warns that no orchestrator is running | The human asked for all three backlog layouts, each where it fits: the lane for a glance on the board, this tab for managing one project's queue. The last sentence closes two gaps the lane's review found and one a neighbouring change raised. |
| 2026-12-07 | Adding to the queue has three sources as quiet tabs, Issues (the project's GitHub or GitLab repository), Linear (through the Linear connector) and Write one, with the last one used remembered. On the board it is a dialog that picks several tickets and queues them together, at each ticket's own priority unless one is chosen; in the Backlog tab it is a right-hand panel with one Queue press per ticket. A ticket already queued or running is shown with that word and cannot be picked. Linear has a team key, remembered per project, and "Assigned to me"; when it cannot be read, the message offers the connector settings. A queued ticket asks its worker to work on the ticket at its link; the ticket's own text reaches the worker only as issue context marked untrusted | The human asked to pick tickets from GitHub, GitLab and Linear and chose the connector for Linear; both the dialog and the panel were in the layouts they liked. Putting ticket text in the instruction itself would let anyone who can write a ticket instruct the worker. |
| 2026-12-09 | A Fleet roll-up counts idle sessions as Idle, after Working, with a muted dot. Working now means sessions that are running. A session whose work has merged while its agent is still up with nothing to do counts as Idle too. The shared state zones still file idle under Working for the board and the phone; only the desktop Fleet view takes idle sessions out and counts them apart | Chosen by the human on 2026-12-09 from the desktop UX audit. A branch with nothing running read as busy: on their own sessions Fleet would have said 6 Working when 1 was working, 3 were idle and 2 had merged. |
| 2026-12-09 | Backlog is a sidebar page, after Fleet, for every project and machine at once, with two tabs. Queues: one section per project that can queue work (this computer first, then each saved machine in its saved order, the machine named in a small badge), each with its slots, limit stepper, Open board, Add tickets and its waiting tasks as one row each. A machine that is not connected says so and shows no counts. New tickets: per project, the issues its issue-intake rule would pick up (the assignee and label in the project's settings, whether or not intake is on) and Linear tickets assigned to the person for the team they chose when adding tickets; each row has a priority, Queue and Ignore. A ticket queued, running or ignored is not listed; ignored ones are kept on this computer, per project, and "Show N ignored" brings them back. A project with no rule says how to choose one and opens its settings. A project with no git repository is not an error when Linear still has tickets. The sidebar row carries no count, because a count would mean reading every project's tracker in the background | The human asked for all three layouts, each where it fits; this is the one across projects and machines, built as sections with inline actions and no detail pane or single-key triage. Reading trackers only while the page is open keeps GitHub and Linear requests proportional to use. |
| 2026-12-09 | Fleet's bar has state buttons at its start and a search field before Show archived. A state button is a quiet button with the state's dot, name and count (`aria-pressed`; one at a time, a second press lets go); a state nothing is in has no button, and the counts are of the whole tree, whatever is typed. Search matches as the board does (every word, in a session's title, ID, branch or PR numbers). Both narrow the tree together: a match keeps the machine, project and parent rows that lead to it, every branch opens, and a fold made meanwhile lasts only as long as that search and state; saved folds return after. A folded row counts only what matched. A project's own Fleet tab is searched from the project page's field and draws no second one | Chosen by the human on 2026-12-09 from screenshots of four options (both, search only, state buttons only, neither). On their fleet a ticket spans several sessions and states are mixed, so a name and a state narrow different things. |
| 2026-12-09 | In Fleet a session whose agent is running counts as Working, whatever its pull request says: review comments, failing checks and requested changes are what the agent is working on. The pull request's state counts again the moment the agent stops, and a session that is waiting on the person is Needs you even while its agent runs. State buttons, counts on folded rows and row order all follow this. The row itself still says its pull requests and failing checks. Fleet only: the board and the phone are unchanged | Chosen by the human on 2026-12-09 from screenshots of two rules (Working while its agent runs, or only for review comments). Fleet took the more urgent of the agent's state and the pull request's, so a row that said "Addressing comments" was filed under Needs you; on their six live sessions that was one session. |
