# Context window

How holaclaw spends a model's context window: what goes into a prompt, what
is cut when a turn does not fit, how compaction shortens a session, and where
that stops working. It matters most for small windows (a local model at 8k).

## Contents

1. [Concepts](#1-concepts)
2. [Building a prompt](#2-building-a-prompt)
3. [Fitting history](#3-fitting-history)
4. [Compaction](#4-compaction)
5. [Stops and warnings](#5-stops-and-warnings)
6. [Limits](#6-limits)
7. [Sizing a small window](#7-sizing-a-small-window)
8. [Thinking models](#8-thinking-models)
9. [Commands and events](#9-commands-and-events)

## 1. Concepts

### Where the window goes

```
window = system + tool schemas + connectors + reply reserve + volatile + history
```

| Part | Holds | Sized by | Cut |
|---|---|---|---|
| **System** | the core prompt, the persona, where files go for an agent with file tools ([sessions.md §8](sessions.md#8-workspace-and-scratch-folders)), the skills index ([skills.md §4](skills.md#4-in-the-prompt)) | core ≤ 350 tokens, persona ≤ ¼ of the window, skills index ≤ ⅛ | never: over a cap, the turn fails (§5) |
| **Tool schemas** | one schema per built-in tool the agent is granted | each description ≤ 100 tokens, the name and the parameters outside the cap | never: over the cap, the turn fails |
| **Connectors** | every connector tool schema, plus the `connectors` fragment naming them ([connectors.md §8](connectors.md#5-tools-the-agent-sees)) | the servers' schemas | never |
| **Reply reserve** | the least room a prompt leaves free for the reply. It is not a limit on the reply (see below) | 1024 tokens, or ¼ of the window if that is less | never |
| **Volatile** | this turn's injections, such as the time and recalled memory ([memory.md §3](memory.md#3-reading)) | what is injected | never; counted before history |
| **History** | the session's transcript since its last compaction | what is left | the only part that is cut (§3) |

**`models.<name>.context` must be the window the server actually runs**, not
the model's maximum or a guess. If it is lower than the server's real window
(for example `context = 8192` while Ollama runs with `num_ctx = 131072`),
holaclaw cuts prompts for no reason. If it is higher, the server rejects the
prompt, or silently drops part of it.

### How long a reply can be

One reply of the model is its answer or the arguments of its tool calls,
plus its reasoning for a thinking model (§8). It can use everything the
prompt left free in the window, not only the reply reserve. The reserve is
what a prompt always leaves free, so the model has that much room even when
the history is at its largest.

holaclaw sends no output limit unless you set one. `models.<name>.max_output`
is the most tokens one reply of that model may have. When it is set, holaclaw
sends it as `max_tokens`, lowered to what the window has left if that is
less.

There are two reasons to set it. With a paid model, it bounds what one step
can spend. With a local server, it stops a model that never ends its reply.
llama.cpp stops by itself at the end of the window, unless it was started
with `--context-shift`. Ollama lets a reply run up to ten times the window.

A reply that still hits a limit is cut off, and holaclaw handles it
([models.md §5](models.md#5-the-chat-model)).

The reserve needs no setting. `limits.reply_reserve` in `agent.toml` still
changes it, but the key is deprecated
([operator.md](guides/operator.md#deprecations)).

### Terms

| Term | Meaning |
|---|---|
| **Fixed overhead** | System plus built-in tool schemas: what every turn pays however short the conversation. Connectors are counted apart. `holaclaw prompt-size` and `BUD001` use this term. |
| **Group** | A message, or a tool call with all its results. A group is kept or dropped whole: a call is never split from its results. |
| **Newest turn** | The newest user message and everything after it: the tool steps of the running turn. |
| **Bulk** | What may be cut from the newest turn: the text of the user message, and every tool result of the turn. |
| **Glue** | What is never cut: tool-call messages, the assistant's text between steps, and images. |
| **Floor** | The least a piece of bulk keeps when it is cut. |

## 2. Building a prompt

Every model call builds its prompt in the same steps:

```
1. system      core, persona, skills index; any over its cap: the turn fails
2. schemas     built-in tools (any description over 100 tokens: the turn fails), then connector tools
3. reserve     1024; at most window/4
4. min tail    system + schemas + connectors + reserve + 512 ≥ window: "window too small"
5. volatile    this turn's injections, taken off what is left
6. history     the newest whole groups that fit in the rest (§3)
7. compaction  now, if the history did not fit; after the turn, if it is over 70% of the rest (§4)
8. limit       max_tokens only if the model has a max_output: that, or what the window has left
```

- **The system prompt and the schemas are a stable prefix.** Nothing in them
  changes within a session, not even the date, so a provider's prompt cache
  and a local server's KV cache can reuse them. Their hash is `prefix_hash`
  on `context.built`.
- **The volatile part goes into the last user message**, after a
  `--- context ---` line, never into the system prompt.
- **A compaction summary is replayed as a user message** starting with
  `[summary] `.
- **A task's reply is an assistant message of its chat**
  ([tasks.md §5](tasks.md#5-delivery)). It is replayed under a
  `[task result: <name>]` line, so the model knows which task sent it and
  can tell you why it arrived or which task to stop.
- **A reply quotes the message it answers.** A message sent with `reply_to`
  starts with a line like
  `[In reply to assistant, 13 Dec 2026 06:35 UTC: "Cheapest is €84…"]`, so
  the model knows what you are answering. Quotes longer than 1024 characters
  are cut. If the quoted message no longer exists, the reply goes without it.

## 3. Fitting history

History is kept newest first, whole groups at a time. When it does not all
fit, the session is compacted right away, in the middle of the turn, and the
prompt is built again from the summary (§4). The model is not sent a prompt
with a hole in it while a summary can fill it.

What follows is the fallback, for when compaction cannot help: it is turned
off for the session, the summarize call failed, or there is nothing left to
summarise. Older groups that do not fit are then dropped.

The newest turn is always kept. When it alone does not fit, holaclaw cuts its
bulk and never its glue. One common cap is lowered over all the bulk, largest
first, until the turn fits. Anything already under the cap is left alone, so
a one-line question or a small result is never touched.

| Part | Floor | How it is cut |
|---|---|---|
| Tool result | 128 tokens (`MinResultTokens`) | keeps its head, then `[… full result truncated, N tokens]`, where N is the size of the stored result. An untrusted result is wrapped in `<untrusted>` again ([security.md](security.md)). A connector's `[result cut at N bytes]` at the end of the stored result is kept after the pointer |
| User text | 256 tokens (`MinUserTokens`), on top of its images | loses its middle, replaced by `[…truncated]` on its own line, so a question asked before or after a paste survives |

The cut exists only in the prompt. The transcript keeps the full text.

Results arrive already capped by their tool, in bytes, before they are
stored: 4 MiB for a connector, 16 KiB for `files`, 8000 bytes for
`browser.do`, 20000 bytes for `web.search`, 1500 bytes for `memory.search`,
and `max_bytes` for `fetch` (256 KiB by default, 2 MiB at most).

## 4. Compaction

Compaction replaces the oldest part of a session's transcript with a summary.
Each session compacts on its own
([identity.md §4](identity.md#4-sessions-and-what-each-token-sees) lists the
sessions), inside the session, so it never overlaps the session's next turn.

It runs when the window needs it, at one of these moments:

| When | Why | Trigger |
|---|---|---|
| **Inside a turn**, before a model call | the history did not fit in the prompt (§3) | `overflow` |
| **Inside a turn**, after a model call | the reply was cut off while the history was over 70% of its budget: it ran out of window. The step is made again from the shorter history | `overflow` |
| **Inside a turn**, when the server rejects the prompt | the estimate said the prompt fits and the server says it is too long. The step is made again from the shorter history, once in a turn (§5) | `overflow` |
| **After a turn** | the history is over 70% of its budget. Compacting now, with the reply already out, keeps the next turn from paying for it | `growth` |

The compaction after a turn starts once the reply is delivered, and the
session is no longer busy while it runs. A message that arrives in the
meantime waits for the summary, then starts its turn from it.

The 70% mark is a share of the real window, less what every prompt pays
(system, schemas, connectors and the reserve). It is not a second, smaller
window: what is under it is free room for replies, and a reply can use all of
it (§1).

A failure is logged and never fails the turn. The turn goes on with what
fits (§3).

```
1. floor      window − system − schemas − connectors − reserve − 512 under max(1024, 15% of window):
              fails with window_too_small
2. counter    3 failed or ineffective attempts since the last commit: off for the session
3. trigger    after a turn only: history under 70% of window − system − schemas − connectors − reserve:
              nothing to do
4. re-arm     after a turn only: after a commit, history must grow by 20% of that budget
              before the next attempt
5. cut        the newest whole groups from a user message, at least 512 tokens, are kept.
              Inside a turn, when that tail is itself over 70% of the budget, the cut is inside
              the running turn: its newest tool steps are kept, at least 512 tokens
6. stage 1    on what is summarised: results over 2000 tokens cut (the full text kept in a blob),
              a repeated result replaced by a pointer to the first, images dropped except in
              the newest 2 user messages and the tool results after them
7. stage 2    one summarize call
8. commit     only if it reclaims at least 25% of the history; otherwise "ineffective"
```

- **The summary** is the model's text, an index of the ids, paths, URLs and
  error strings found in what it covers, a note naming the skills to reload
  ([skills.md §4](skills.md#4-in-the-prompt)), and the line *You can search
  older messages with memory.search*.
- **A long turn compacts itself.** When one turn's tool results outgrow the
  window, the summary covers the start of that turn: the question and its
  first steps. The summary then carries a `Request in progress:` line that
  quotes the question (up to 1024 characters), so the model still reads what
  it was asked and not only a paraphrase. The newest step stays as it is.
  A message that arrives while the turn runs, such as a reaction, is not
  taken for the question.
- **It is untrusted** when anything it covers was, so compaction cannot
  launder injected content into trusted context. The quoted question stays
  trusted, unless it was untrusted itself.
- **One failure is enough for a turn.** A compaction that fails inside a
  turn is not tried again in that turn, nor right after it. The turn goes on
  with what fits (§3). The one exception is a prompt the server rejects
  (§5), which gets its own attempt. Finding nothing to summarise yet is not
  a failure. This happens when a first message is too large for a new
  session. The next tool step of the turn tries again.
- **It becomes recall.** The summary is stored as a recall row in the
  session's memory partition ([memory.md §6](memory.md#6-recall)), except
  for tasks.
- **Nothing is deleted.** The transcript stays in the store; the session's
  compaction point moves, and the next prompt starts from the summary.
- **The summarize call** uses the agent's `summarize` model, or `chat`. It
  keeps 1024 tokens free for the summary, at most a quarter of that model's
  window, and limits it only by that model's `max_output`. A transcript too
  large for its window loses its middle.
- **Turned off** after three failures, a session no longer compacts: old
  history is only dropped (§3).
- **In `holaclaw chat` without a daemon**, nothing compacts. Old history is
  only dropped.

## 5. Stops and warnings

| Condition | Where | Effect |
|---|---|---|
| Core prompt over 350 tokens | every call | the turn fails: `context budget: core is N tokens, cap 350` |
| Persona over ¼ of the window | every call | the turn fails (`persona`) |
| Skills index over ⅛ of the window | every call | the turn fails (`skills`) |
| A built-in tool description over 100 tokens | every call | the turn fails (`tool description <name>`) |
| System + schemas + connectors + reserve + 512 ≥ window | every call | the turn fails (`window too small`) |
| Compressible budget under max(1024, 15% of the window) (§4) | compaction | compaction fails with `window_too_small`; turns still run, and old history is only dropped |
| Fixed overhead over ¼ of the window, or any of the failures above | `holaclaw check`, `BUD001` | error |
| Fixed overhead over 1500 tokens | `holaclaw check`, `BUD001` | warning |
| Connectors over ¼ of the window | `holaclaw check` and `prompt-size`, `BUD002` | warning |

The rules are listed in [check-rules.md](reference/check-rules.md).

### When the server rejects a prompt

A prompt is sized with estimates (§6), so the server can still find it too
long. It answers with a `context_overflow` error, which `model.error`
records.

1. The session is compacted right away, and the step is made again from the
   summary. This happens once in a turn, even when the turn already
   compacted before that prompt.
2. If the prompt is rejected again, or there was nothing to compact, the
   turn ends. The person gets a reply that says the conversation has grown
   too long for the model and asks them to start a new one.

A fallback model can have a smaller window than the main one. When it
rejects a prompt that was sized for the main model, the prompt is first
built again for the fallback's window. This does not use up the one
compaction above.

The turn does not fail, so the person is not told that something went wrong.
A rejection on a short conversation means `models.<name>.context` is higher
than the window the server runs (§1).

## 6. Limits

- **When even the floors do not fit, the floors win.** This is only reached
  when compaction could not shorten the turn (§3). The prompt goes over the
  history budget, into the reply reserve, rather than lose the question. The
  model then has less room to answer, and a large enough turn goes over the
  window itself. Twelve results at their floor already cost about 1500
  tokens. A turn like that means the window is too small for the tools the
  agent was granted.
- **A cut result cannot be read back.** The pointer tells the model that the
  result was cut and by how much, but no tool returns the rest. `files.read`
  can read a file again by range (`offset`, `limit`); any other tool can only
  be called again, which adds bulk and lowers the common cap further.
- **The cut changes at every step.** Each tool step adds bulk, so the cap goes
  down, and earlier results and the user's text are cut again, harder. From
  the newest user message onwards the prompt changes every step: the cache is
  not reused past it, and the model sees a slightly different question each
  step.
- **A compaction inside a turn costs a model call.** The person waits for
  the summary before the answer goes on. It also moves the start of the
  prompt, so the provider's cache starts again from there.
- **A reply longer than the room is still cut off.** Compaction gives the
  window back, not more of it. A single tool call larger than the window
  less the fixed parts cannot be made in one step, and the model is told to
  send it in parts ([models.md §5](models.md#5-the-chat-model)).
- **Only plain results are cut.** A tool result with attachments, or one that
  names a sender, is glue: it is never cut.
- **Images are never cut.** Each image sent to a vision model costs a flat
  800 tokens, so a few images can fill a small window on their own.
- **Estimates, not exact counts.** Tokens are estimated from the text, not
  counted with the model's tokenizer, so a cut turn can land a few tokens
  over the budget.
- **The estimate is corrected inside a turn, not across turns.** Every
  response reports how many prompt tokens the server counted. When that is
  more than the estimate, the next prompts of the turn give the history that
  much less, and a reply that much less room. A model that counts 30% more
  than the estimate gets prompts about 30% smaller for the rest of the turn.
  A count under the estimate changes nothing: the budget is never raised.
  The next turn starts from the plain estimate again, so its first prompt
  can still be rejected (§5).

## 7. Sizing a small window

An example: window 8192, 38 tool schemas of which 5056 tokens were connector
tools, and a 1024-token reply reserve. That left about 500 tokens of history.
Two connector results (about 1100 tokens) already did not fit.

- **Set `context` to the window the server runs.** Check it first: it is the
  cheapest fix.
- **Keep the fixed overhead and the connectors under a quarter of the window
  each** (`BUD001`, `BUD002`). Together that still leaves half for the
  reserve, the volatile part and history. `holaclaw prompt-size --agent
  <name>` prints an agent's fixed overhead.
- **Leave room for a real turn**: a question plus two or three results of a
  few hundred tokens each, plus 800 tokens per image.
- **Grant a small model only the connectors it needs.** Every connector tool
  is paid on every turn, whether it is called or not.
- **For a thinking model**, see §8.

## 8. Thinking models

A thinking model spends its reasoning from the same room as its answer:
what the prompt left of the window, or `max_output` when the model has one
(§1). With a `max_output` too low for both, a long answer can come back
empty (`finish: length`, no text). A summarize call that thinks until it is
cut off fails with "summarize model returned no text", which counts towards
the three failures that turn compaction off.

`models.<name>.reasoning` sets the effort of every call to that model:

| Value | Effect |
|---|---|
| unset | the model's default |
| `"none"` | thinking off |
| `"minimal"`, `"low"`, `"medium"`, `"high"`, `"xhigh"`, `"max"`, `"ultra"` | passed through; the model may refuse a level it does not support |

The levels are the union of what OpenAI, OpenRouter and Ollama accept, and
the config refuses any other value. holaclaw does not check the value against
the model, so a level the model does not support fails every call to it.

- **A call that sets its own effort keeps it.** Every call of the browser
  executor does: a move `low`, the rest `none`.
- **On the wire**, every provider but `codex` sends the effort twice: as
  `reasoning_effort`, which OpenAI reads, and as `effort` in OpenRouter's
  `reasoning` object (with `enabled: false` for `none`), which Ollama's `/v1`
  reads when both are present. `codex` does not send it.

To keep thinking for chat but not for compaction, declare the same model
twice:

```toml
# config.toml
[models.local]
provider = "ollama"
id       = "hf.co/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL"
context  = 147456
tools    = true

[models.local-fast]
provider  = "ollama"
id        = "hf.co/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL"
context   = 147456
tools     = true
reasoning = "none"
```

```toml
# agents/main/agent.toml
[models]
chat      = "local"
summarize = "local-fast"
```

If you set `max_output` on a thinking model, leave room in it for the
reasoning and the answer. The same goes for a tool call: an agent that
writes whole documents with `files.write` needs room for the document in one
call, or it has to write it in parts
([models.md §5](models.md#5-the-chat-model)).

## 9. Commands and events

```
holaclaw prompt-size [--agent A]    the prompt's parts offline, with no history, and BUD002
holaclaw check                      BUD001 and BUD002, among the other rules
```

`prompt-size` prints one row per fragment (`core`, `persona`, `files`, `skills`,
`connectors`, `tool:<name>`, `connector:<id>.<tool>`), then the totals:
system, tool schemas, connectors, fixed overhead, history, volatile, reply
reserve, total and window. See [cli.md](reference/cli.md).

At run time, every prompt emits `context.built` with the same numbers, and
the terminal UI draws them as the context bar under the prompt box.

| Event | Carries |
|---|---|
| `context.built` | `window`, `system`, `tool_schemas`, `connectors`, `history`, `volatile`, `reply_reserve`, `total`; each fragment's name, tokens and hash; `prefix_hash`; the message and memory ids in the prompt; `overflow` (the history did not fit) and `needs_compaction` |
| `model.response` | `estimated_prompt_tokens`, the `total` of the prompt it answers, next to `prompt_tokens`, what the server counted. A wide gap means another tokenizer, or a wrong `models.<name>.context` |
| `context.compacted` | `trigger` (`overflow` inside a turn, `growth` after one), `outcome` (`committed`, `failed`, `ineffective` or `disabled`), `reason` and `detail`; `before`, `after` and `reclaimed` history tokens; `summarised_messages`, `summary_msg_id`, `compaction_point`, `anchors`; `compact_fails`; the summarize call's usage |

The events are listed in [events.md](reference/events.md), and the keys
(`models.<name>.context`, `models.<name>.max_output` and
`models.<name>.reasoning` in `config.toml`) in [config.md](reference/config.md).
