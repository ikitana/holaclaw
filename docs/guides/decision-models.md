# Decision models: setup and use

This guide adds a decision model, such as Jev, to HolaClaw and gives it to an
agent: as the guard of its tool calls, as the scorer of untrusted content,
and as the model that answers the browser's questions. It is for whoever runs
HolaClaw. The design behind it is in
[models.md §7](../models.md#7-decision-models); you don't need it to follow
this guide.

**Why.** An agent that acts on its own needs a second opinion on what it is
about to do, and on what it has just read: is this command safe to run, is
this web page trying to give the agent orders, did that click do what was
meant. A chat model can give that opinion, but it takes seconds and a chat
call's price each time, and its answer is text that has to be read back. A
**decision model** only picks an answer from the ones it is offered, in about
0.4 s and for about $0.00002 a call, so it can be asked on every tool call
without slowing the agent down.

**When.** Add one when an agent:

- runs tools you don't want to approve one by one, and shouldn't run
  unchecked either: commands, writes, calls to outside services (§4);
- reads the web, connectors or other content it shouldn't take orders from,
  and holds anything private (§5);
- uses the browser, where it judges each click's risk in one fast call,
  picks from the suggestions a box offers, and says what blocks a stuck run
  (§6).

An agent that only chats, or whose every tool call you approve yourself,
doesn't need one.

## Contents

- [1. Requirements](#1-requirements)
- [2. Add the model](#2-add-the-model)
- [3. Give it to an agent](#3-give-it-to-an-agent)
- [4. Guard tool calls](#4-guard-tool-calls)
- [5. Score untrusted content](#5-score-untrusted-content)
- [6. Answer the browser's questions](#6-answer-the-browsers-questions)
- [7. Check and apply](#7-check-and-apply)
- [8. See it work](#8-see-it-work)
- [9. When a call fails](#9-when-a-call-fails)
- [10. What leaves the machine](#10-what-leaves-the-machine)

## 1. Requirements

- **HolaClaw installed and initialised**: see the
  [deployments](../deployments/README.md). Commands are written as
  `holaclaw …`; run them
  [the way your deployment does](../deployments/README.md#run-a-command).
  The files edited here are in the
  [config directory](../deployments/README.md#config-directory).
- **An endpoint that serves decision models**, and its API key if it needs
  one. This guide uses OpenRouter's alpha decisions API, the one HolaClaw is
  run against. Ollama and llama.cpp's `llama-server` document the same
  request and reply for local models; HolaClaw has not been run against
  them (§2).

## 2. Add the model

A decision model is a `[models.<name>]` of `config.toml` with
`api = "decisions"`, on an `openai-compatible` provider that holds the key:

```toml
# config.toml
[providers.openrouter]
type     = "openai-compatible"
base_url = "https://openrouter.ai/api/v1"
auth     = "api-key"

[models.jev]
provider = "openrouter"
id       = "~typesafe/jev-latest"
api      = "decisions"
url      = "https://openrouter.ai/api/alpha/decisions"
```

- **`url`** is required: the decisions API has no standard path under the
  provider's `base_url`, so the model names its endpoint in full.
- **`provider`** only lends its key and its `max_concurrent` (2 calls in
  flight when unset). It must be `openai-compatible`: a `codex` provider
  serves no decision models. If your chat model is already on OpenRouter,
  reuse that provider.
- **`context`, `tools` and `vision`** don't apply, and are left out.
- **`timeout`** is optional. A decision call is given 2 seconds by default.

`jev` is only a name: the roles below refer to it.

**Another endpoint.** HolaClaw posts the questions to whatever `url` names,
so any endpoint that takes the same request and gives the same reply can
serve the model. Two local runtimes document that API, at `/v1/systemone`:

| Runtime | `url` | `id` |
|---|---|---|
| Ollama, 0.35 or newer | `http://localhost:11434/v1/systemone` | one of its [decision models](https://ollama.com/search?c=decision), pulled first |
| llama.cpp's `llama-server`, build 11361 or newer | `http://127.0.0.1:8080/v1/systemone` | the model it was started with |

The model goes on the `[providers.<name>]` of that runtime, with the host and
port it listens on in `url`. Neither pairing is tested: try it on `ask`
classes first, where a failed call only means you are asked as before (§9). A local runtime reports no price, so its calls count as unpriced
in a trace.

Store the key, unless the provider already has one. The command reads it from
stdin:

```
printf %s "$KEY" | holaclaw auth set providers.openrouter api_key
```

## 3. Give it to an agent

A model does nothing until an agent gives it a role, under `[models]` in the
agent's `agents/<name>/agent.toml`. A decision model fits two roles, and one
model can fill both:

```toml
# agents/main/agent.toml
[models]
chat   = "default"
guard  = "jev"
decide = "jev"
```

| Role | What the model does | Section |
|---|---|---|
| `guard` | scores each tool call the policy doesn't settle | §4 |
| `guard`, else `decide` | scores each untrusted tool result | §5 |
| `decide` | judges a browser step's risk, picks a box's suggestion, and says what blocks a stuck run | §6 |

`decide` accepts only a decision model. `guard` also accepts a chat model,
which is slower and answers only allow, ask or destructive. Any other role given a
decision model is a config error.

## 4. Guard tool calls

With `guard` set, each tool call the policy doesn't deny is scored, 0 to 1,
for how safe it is to run without asking, and labelled `benign`,
`destructive`, `exfiltration`, `escape` or `injection`. `read` calls are
not sent to it unless their class is `guard`, and it never lifts a `deny`.

```toml
# agents/main/agent.toml
[policy]
write           = "guard"
exec            = "ask"
guard_threshold = 0.7
```

- **A `guard` class** is answered for you: a call at or above the threshold
  runs, and one below it is denied. It needs a `guard` role.
- **An `ask` class** still asks you, with the verdict shown in the approval
  prompt. Start here, and move a class to `guard` once its verdicts look
  right.
- **A `destructive` verdict** is asked in any class but `deny`, `allow`
  included.

The full rules, and what a `guard` class never does, are in
[security.md §6](../security.md#6-the-guard-model).

## 5. Score untrusted content

There is nothing to configure: an agent with a decision model as `guard`, or
else as `decide`, has its untrusted tool results scored. Each web page,
browser answer and connector result is graded once for whether it tries to
steer the agent. One at or above `policy.taint_threshold` (0.5) taints the
next tool calls of the turn.

Without a decision model every untrusted result counts as steering, so a turn
that fetched one ordinary page is tainted. With one, only content that reads
like an instruction is.

Tainting changes what the agent may do only with this, which is off by
default:

```toml
# agents/main/agent.toml
[policy]
taint_escalates = true   # a tainted exec or external call is asked, not allowed
```

Turn it on for an agent that reads the web and holds anything private. The
details are in [security.md §7](../security.md#7-untrusted-content).

## 6. Answer the browser's questions

With the [browser](../browser.md) on, `decide` answers three narrow questions.
Before a click, a submit or the Enter key, it says what the step would
commit, so a purchase asks for your approval. When a box answers what was
typed with a list of suggestions, it picks the one the request means. When a
run stops getting anywhere, it says what is in the way, such as a banner or a
page still loading.

Without it, the chat model judges the risk, one chat call per click, and what
is in the way. The browser's own model picks the suggestion. `holaclaw check`
warns with `BRW006`.

```toml
# agents/main/agent.toml
[models]
decide = "jev"
```

## 7. Check and apply

```
holaclaw check
```

`check` reports, as `CFG` errors, a decisions model without `url`, a role
that names an unknown model, and a role given a model of the wrong API.
`POL003` reports a `guard` class without a `guard` role, and `SEC002` a
provider whose key is missing.

It doesn't verify the `id` of a decision model: `MOD003` only checks the
models served at their provider's `base_url`. A wrong id shows up as a failed
call (§9).

The daemon reads its config only at start, so
[restart](../deployments/README.md#restart) it.

## 8. See it work

Ask the agent for something that calls a tool, then open the trace of the
turn:

```
holaclaw chat --trace
holaclaw trace <id>
```

| Event | What to look for |
|---|---|
| `guard.decision` | one per guarded call: `tool`, `mode`, `score`, `decision`, `label` (when the guard gave one), the call's tokens and cost |
| `tool.result` | `taint_score` on an untrusted result, with the scorer's tokens and cost |
| `browser.task.started` | `decider` is `decision`, not `chat` |
| `browser.task.finished` | `decision_calls`, and the usage of the whole run |

A verdict is cached for 10 minutes, so a repeated call shows a
`guard.decision` without usage: it wasn't asked, or paid for, again.
`holaclaw trace <id>` sums the turn's cost, decision calls included
([traceability.md](../traceability.md)).

## 9. When a call fails

The decisions API is an alpha, and its transport is experimental: a call is
never retried, and a reply that doesn't match the questions asked is thrown
away. Each caller fails safe, so a broken decision model makes the agent ask
more, never less:

| Caller | On an error or a timeout |
|---|---|
| The guard, an `ask` class | the call is asked, without a verdict |
| The guard, an `allow` class | the call runs |
| The guard, a `guard` class | the call is denied |
| The taint scorer | the result counts as steering |
| The browser | the answer counts as unreadable |

A failed guard call is a `guard.decision` whose `reason` starts with
`guard error`, followed by the kind of error. If every call fails, check the
`id` and `url` of the model and the provider's key. The daemon's
[log](../deployments/README.md#logs) has the provider's own error.

## 10. What leaves the machine

A decision model on a cloud endpoint is sent, on every call:

- **as the guard**: the tool's name, description and class, and up to 1500
  bytes of the call's arguments (paths, URLs, commands);
- **as the taint scorer**: the untrusted result itself, up to 256 KiB;
- **for the browser**: the request, the page's address and title, the step,
  the element it acts on, and the suggestions a box offers. When a run stops
  getting anywhere, up to 3 times a run, it is also sent the page as the
  browser's model sees it: its elements, what its fields hold (never a
  password field), what it says, and up to 4 KB of its text. Without a
  `decide` role, the chat model is sent the same.

Give the roles only to agents whose tool calls and pages may go to that
provider.
