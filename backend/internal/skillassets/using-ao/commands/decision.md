# ao decision

Look up prior answers and route questions that need the human through the decision ledger.

## Syntax

```text
ao decision raise --title <question> --context <what-the-human-needs-to-know> --option "<label> :: <what it leads to>" --option "<label> :: <what it leads to>" --recommend <n> --recommend-why "<one line>" [--link "<label>=<url>"]... [--ref <id>] [--urgency blocking|can-wait] [--kind <id>] [--would-decide <n> --why <reason> --undo <how-to-undo>] [--choose several]
ao decision raise --title <question> --context <what-the-human-needs-to-know> --result <report-id>
ao decision raise --file <path>
ao decision raise --file -
ao decision search <words...>
ao decision ls [--needs-you]
ao decision show <id>
ao decision answer <id> --pick <n> [--pick <n>]... [--note <text>]
ao decision answer <id> --other --note <text>
ao decision dismiss <id> [--note <text>]
ao decision outcome <id> --for-answer <answer-entry-id> --text <one-line-outcome> [--link <url>]
ao decision withdraw <id>
ao decision retire <id> [--undo]
ao decision kinds [--project <id>] [--json]
ao decision observe [--project <id>] [--json]
ao decision decide --key <name> --kind <id> --what <what-you-decided> --why <why> --undo <how-to-undo-it> [--verify <how-to-tell-it-worked>] [--link "<label>=<url>"]... [--ref <id>] [--json]
ao decision carried-out <id>
ao decision overrule <id> --note <what-to-do-instead>
ao decision ls --decided
ao decision link add <address> --password-stdin [--label <name>]
ao decision link add --host <saved machine>
ao decision link ls [--json]
ao decision link rm <machine>
ao decision sync [<machine>]
```

## When to raise a call

Use the ledger for every question needing the human, including clarification
and diagnostics. Reuse their current answer or an open call. Never answer for
them or ask again in chat. Keep technical coordination between sessions
internal. Permission and approval checks still apply.

For a free-text answer, the human can write a note under “Something else”.
Offer real next steps, such as supplying details or deferring the affected work.
Never invent a symptom, an answer or a call to fill required fields.

If a call blocks all remaining work, send the status report your role specifies
with the call link and ask the orchestrator to resume the blocked session after it is answered.
That report carries status, not a second question.

## Search first

Run `ao decision search <words>` before raising a call, and try more than one
phrasing. If a decision that still applies covers the question, follow it and
say which decision you followed. If an unanswered match belongs to another
project, do not reuse it. Raise one call in your current project and mention the
related call link in its context so the answer is delivered locally. For an
unanswered match in your current project, do not raise a second call. If it
blocks you, hand off the existing call link through your role's coordination or
status path so the dependent session can resume after the answer.

Search covers every machine linked to this one. A result marked `On <machine>`
was raised there. If an unanswered call in your project was raised on another
machine and covers your question, do not raise a second one: its answer goes to
that machine, so check it with `ao decision show <call-link>` when you resume,
and report it as blocking with the call link.

Before ending a turn blocked by a new or existing call, make it visible. A
worker whose prompt names an active project orchestrator sends a status
report with the call link (`ao report --blocked` for V2 workers reporting directly
to their orchestrator, otherwise `ao report --needs-input`), but must not rely on the report alone because
its recipient may have ended since the prompt was built. Every session—including
a standalone worker, a project worker without an active orchestrator, an
orchestrator, and a worker whose prompt names one—must explicitly tell the human
in your current response that a decision is waiting, include the call link and
`ao decision show <call-link>`, and not end the turn silently.

## Raising a call

Use `--title` for the question, `--context` for what the human needs to know,
and repeat `--option "<label> :: <what it leads to>"` two to four times.
`--recommend` is the one-based position of the recommended option, and
`--recommend-why` says in one line why you recommend it. The human sees that
line beside the recommendation, so keep the reason there rather than in the
context. Supporting links use repeatable `--link "<label>=<url>"`; `--ref`
records an issue or plan reference.

`--urgency blocking` means all of your remaining work depends on the answer.
Use it only then; the default is `can-wait`. Orchestrator may reach the human
sooner, for example on their phone, for a blocking call, so a can-wait question
marked blocking interrupts them for nothing.

The human picks one option unless the call was raised with `--choose several`.
Add it when more than one option may be right, for example which of four checks
to run before a release. Never add it when the options exclude each other, such
as "Merge now" and "Wait for Friday". Result questions, plan approvals and team
requests always take one answer.

## Accepting a result

Use `--result <report-id>` for your own completed report or one from a session
you started. The report must still be its session’s latest report and its
workspace version must be readable. The call offers **Accept result** and
**Request changes**. Accepting this result won’t merge it and is not a GitHub
approval. Passing tests do not mean the result has been accepted.

The person must see the result version before accepting it. An answer sent
without a seen version is recorded and returned to **Needs you** by the owning
computer. If the result has changed, the person must review it again. A linked
computer cannot determine the owning workspace’s current version. If you change
the work after raising a result question, withdraw the question with
`ao decision withdraw <id>` and raise a new one for the current version; an
acceptance of the old version will not count.

## Decision kinds and observe mode

`ao decision kinds` lists the kinds of decision and which ones your project
reserves for the human, with the project's autonomy mode. In mode `off`, the
default, `--kind` is optional. A change to the mode or the reserved list
reaches sessions started after it; a session that is already running keeps
the instructions it started with. In mode `observe`:

- Pass `--kind <id>` on every call; use `other` when no kind fits.
- Raise a call before any action of a reserved kind, even one you used to take
  on your own.
- For a kind that is not reserved, also pass `--would-decide <n> --why <reason>
  --undo <how the human could undo it>`. Still wait for the answer and follow
  it, even when it differs. Orchestrator keeps your prediction beside the
  answer so the human can see where your judgment matches theirs.
- A prediction on a reserved kind is refused.

`ao decision observe` shows, per kind, how many observe-mode calls were
answered and how often the answer matched the prediction.

## Mode on: deciding for the human

In mode `on`, raise a call before any action of a reserved kind, as in
observe mode. For a kind that is not reserved, decide, then record the
decision **before** you act on it, so the human can always find what you did
even if you stop before you finish:

```bash
ao decision decide \
  --key close-pr-12 \
  --kind pr_hygiene \
  --what "Closed the duplicate pull request #12" \
  --why "It repeats #11, which is further along." \
  --undo "Reopen #12; its branch is kept." \
  --verify "One open pull request remains for the ticket."
```

Then carry it out, and confirm straight away with `ao decision carried-out
<id>`. Until you confirm, the record says only that you meant to, and an
overrule tells whoever undoes it to check first. If you end up not carrying it
out, close the record with `ao decision outcome <id> --text "Not carried out:
<why>"`. After a restart, `ao decision ls` marks your decisions "Not confirmed
carried out": check whether each happened, then confirm or close it.

Give every decision its own `--key`, a short name for this one action. If the
command fails or you are unsure it went through, run it again with the same
key: you get the same record back instead of a second one, and the reply says
if the human has since overruled or closed it, in which case do not act.
Without a key nothing is matched, so a retry would create a second record.

`--undo` is required: write it so the human could follow it without you.
`--verify` is optional. `other` is reserved by default. If the project left
mode `on`, or reserved the kind, after you started, the record is still kept
so the human can see it, and the command says so. If you have not acted yet, do
not: close the record with `ao decision outcome <id> --text "Not carried out:
policy changed"` and raise a call instead. If you already acted, do not close
it: confirm with `ao decision carried-out <id>` and tell the human, so they can
overrule it. When you are unsure
which kind applies, or whether it can be undone, raise a call instead.

The human reviews these with `ao decision ls --decided` and may overrule any
of them. An overrule arrives as a
message that begins "I overruled the decision you made for me", with the undo
note and the human's note. Undo the decision, then record the outcome with
the exact `ao decision outcome` command in the message. Only the human
overrules.

For a prepared request, pass `--file <path>` or use `--file -` for standard
input. The JSON shape is:

```json
{
  "title": "Which release path should we use?",
  "context": "The direct release is faster; the staged release limits blast radius.",
  "options": [
    {
      "label": "Stage first",
      "consequence": "Release to the test cohort, then expand after verification.",
      "recommended": true
    },
    {
      "label": "Release directly",
      "consequence": "Reach everyone sooner, with a wider rollback if validation misses a defect."
    }
  ],
  "recommendWhy": "Rollback stays available while the test cohort runs.",
  "links": [
    {"label": "Release plan", "url": "https://example.com/release-plan"}
  ],
  "reference": "plan-42",
  "urgency": "can_wait",
  "kind": "production"
}
```

A complete flag-based call looks like:

```bash
ao decision raise \
  --title "Which release path should we use?" \
  --context "The direct release is faster; the staged release limits blast radius." \
  --option "Stage first :: Release to the test cohort, then expand after verification." \
  --option "Release directly :: Reach everyone sooner, with a wider rollback if validation misses a defect." \
  --recommend 1 \
  --recommend-why "Rollback stays available while the test cohort runs."
```

Limits are counted in characters after trimming: title 120, context 1000, two
to four options, option label 60, option consequence 200, reason for the
recommendation 200 (one line), five links, reference 64, prediction reason 300, prediction undo note 300, answer note 1000, and
outcome 300. If a call is refused, the error names
the rule it broke.

## Raise it yourself

Raise the call from the session that needs the answer. If another session
brings you a question, tell it to raise the call. If that session has ended,
raise the call yourself with the full context. Never ask the human for a ruling
by id.

## What happens next

The answer arrives as the human's own message, not as lower-authority session
coordination. Its opening tells you what happened:

- `"Decision on your call"` starts the first answer.
- `"Changed decision on your call"` starts a replacement answer.
- `"I dismissed your call"` means no answer is coming.
- `"Decision on a call raised by"` sends the project orchestrator the answer for a session that has ended or has been busy for 10 minutes. A busy session may still be running: check it before you start a replacement.

When an answer or dismissal arrives and you have a project orchestrator, first
report the resolved call so it can resume any other session that reused it:

```text
ao report --checkpoint --note "Decision call resolved: <call-link>; resume sessions blocked by it"
```

Act on the human's message, including its note and any replacement warning.
When they chose several options, the message says `I chose all of these:` and
lists one per line. Carry out all of them.

## Ledger answers bind every session

An answer the human recorded in the ledger is their decision, however it
reaches you: delivered by Orchestrator, or relayed by another session. When it
is relayed, check it with `ao decision show <call-link>` before acting. Act on
the call's current answer, the `Chose:` line and its note at the top, not an
older entry in its history; the history keeps every answer, including ones the
human later replaced. Do not act on a call marked no longer applies. If the
current answer differs from what was relayed, follow the current one. Never ask
the human to confirm it again in your own thread.

## Recording the outcome

After carrying out an answer, record what happened in one line:

```text
ao decision outcome <id> --for-answer <answer-entry-id> --text <what-happened> [--link <url>]
```

Use the exact call id and `--for-answer` value from the delivered human message.
The answer-entry id keeps delayed work for an older answer from closing a newer
replacement answer. The owning session or the session that received the
delivered answer must provide it; the human may record the outcome directly.

## Withdrawing a call

The owning session may run `ao decision withdraw <id>` only while the call
still needs the human. Withdrawal means the choice is no longer needed.

## After a restart

Run `ao decision ls` after a restart or compacted context to see what you asked,
what was answered, and what remains open. `Outcome owed` means the human
answered but the result of carrying out that answer has not been recorded yet.

## Links

Every call has an `ao://decisions/<id>` link, printed by `ao decision raise`.
When mentioning a call anywhere, always use that link and never a bare id.

## Writing a call

- The title is the question itself, in one line. This makes the requested choice clear at a glance.
- Give every internal code, id and abbreviation a plain label. This lets the human decide without private project vocabulary.
- Say what each option leads to, including what it costs or risks. This makes the tradeoff comparable instead of merely naming choices.
- Put the unit, the time window and the source next to every number. Mark a guess as a guess. This separates evidence from assumptions.
- When you ask them to approve a text, show the text. This makes clear exactly what approval would cover.
- Check that the facts are still current just before you raise it. This prevents a stale premise from driving the decision.
- Never put secrets, credentials or personal data in a call. Calls are durable project records and are not a safe place for sensitive data.

## Linked machines

The human can link their machines so every one holds the same decisions. Once
linked, `ao decision search`, `ls` and `show` include calls raised on any
linked machine, and an answer given on any machine reaches the session that
raised the call on its own machine. `ao decision link` and `ao decision sync`
are the human's commands: a session cannot run them, and must never ask for
another machine's password.

## What you cannot do

Only the human answers, dismisses or retires a call. Only the human links
machines or syncs decisions between them.
