# Agents

This document explains what an agent is, how to configure one, and what
happens when it answers a message.

How the prompt fits into the model's window is covered in
[context.md](context.md). What an agent is allowed to do with its tools is
covered in [security.md](security.md).

## Contents

1. [What an agent is](#1-what-an-agent-is)
2. [Files](#2-files)
3. [Which agent answers a message](#3-which-agent-answers-a-message)
4. [Configuration](#4-configuration)
5. [Tools](#5-tools)
6. [The prompt](#6-the-prompt)
7. [How a turn runs](#7-how-a-turn-runs)
8. [When a turn stops early](#8-when-a-turn-stops-early)
9. [Changing an agent](#9-changing-an-agent)
10. [Checks and events](#10-checks-and-events)
11. [Limits](#11-limits)

## 1. What an agent is

An agent is the assistant people talk to. It has a persona, a model that
answers, a set of tools it can use, and rules about when those tools need
approval.

Each agent is a folder under `agents/` in the config directory.
`holaclaw init` creates the default one called `main`. You can add more
later on. For example one agent for planning trips and another one for your business.

Each agent has its own conversations, memory, skills, tasks and workspace.
Nothing one agent learns is visible to another. You can think as each agent
as an individual assistant or coworker.

Providers, models, channels, and connectors are configured globally. Each assistant
uses the ones you chose for them. 

## 2. Files

```
agents/main/
  agent.toml     # models, tools, policy and limits
  prompt.md      # the persona
  skills/        # the agent's skills (see skills.md)
```

Both `agent.toml` and `prompt.md` are required. The daemon does not start
without at least one agent.

The folder name is the agent's name. It may use lower-case letters, digits,
`-` and `_`, and must start with a letter or digit.

Each agent also has a **workspace**, a folder under the data directory:
`<data_dir>/workspace/<name>/`. Every conversation of the agent shares it.
Each conversation also has a private **scratch folder**. Files go there by
default, and `exec` runs commands there. The `files` and `attach` tools can
only reach those two folders
([sessions.md §8](sessions.md#8-workspace-and-scratch-folders)).

This is the agent `init` creates:

```toml
# agents/main/agent.toml
version = 1
tools = ["memory", "files", "attachment", "fetch", "attach", "task"]

[models]
chat = "local"

[policy]
read     = "allow"
write    = "allow"
external = "allow"
exec     = "deny"
```

```markdown
<!-- agents/main/prompt.md -->
You are Hola, a concise and friendly assistant.
```

## 3. Which agent answers a message

The agent is chosen by where the message came from. The model never chooses
it.

| Message from | Agent |
|---|---|
| A channel (Telegram, Slack, …) | the channel's `agent` in `channels.toml`, or `main` |
| An app or the API | the `agent` field when the session is created, or `main` |
| `holaclaw chat` | the `--agent` flag, or `main` |
| A scheduled task | the agent that created the task |

If one person talks to two agents, they are two separate conversations, with
separate memory.

## 4. Configuration

This example shows the main settings of `agent.toml`. Every key is listed in
the [config reference](reference/config.md#agenttoml).

```toml
version = 1

# Built-in tools the agent may use (see §5).
tools = ["memory", "files", "fetch", "attach", "task", "exec"]

# Connectors from connectors.toml whose tools the agent may use.
connectors = ["github"]

# Which model does which job. Only chat is required.
[models]
chat      = "local"
fallback  = "cloud"
summarize = "local-fast"

# Whether each kind of tool runs, needs approval, or is refused.
[policy]
read       = "allow"
write      = "allow"
external   = "allow"
exec       = "ask"
exec_allow = ["git status", "git log"]

[limits]
max_steps     = 12
reply_reserve = 1024

[browser]
allow = ["example.com"]

[skills]
disabled = ["release"]
```

| Section | What it controls | Details |
|---|---|---|
| `tools`, `connectors` | the tools the agent can use | §5, [connectors.md](connectors.md#5-tools-the-agent-sees) |
| `[models]` | the model for each job: chatting, summarizing, describing images, and so on | [models.md](models.md#4-roles) |
| `[policy]` | which tool calls run on their own, which need approval, and which are refused | [security.md](security.md#4-tools-and-policies) |
| `[limits]` | how many steps a turn may take, and how much room the answer gets | §8, [context.md](context.md#2-building-a-prompt) |
| `[browser]` | whether the agent may use the browser, and which sites | [browser.md](browser.md) |
| `[skills]` | skills the agent should not use | [skills.md](skills.md#3-eligibility) |

## 5. Tools

You choose an agent's tools with the `tools` list. You can name a single
tool, like `files.read`, or a whole group, like `files`, which gives
`files.read`, `files.list`, `files.write` and `files.rm`.

Some tools are added without being listed:

| Tool | Added when |
|---|---|
| `skill.load`, `skill.save`, `skill.forget` | always |
| `react` | always |
| `image.generate` | `models.image` is set |
| `browser.do` | the browser is turned on in `config.toml`. To keep an agent off it, set `enabled = false` under `[browser]` |

The agent is not offered a tool it could not use in that conversation:

- `skill.save` and `skill.forget` are only offered to owners and admins.
- `skill.load` is not offered when there are no skills to load.
- `react` is only offered on channels that support reactions.
- Scheduled tasks get no memory tools, no skill-writing tools and no `react`.

Being offered a tool does not mean every call runs. Each call still goes
through the policy, which can ask a person for approval or refuse it.

## 6. The prompt

Every request to the model starts with the same three parts:

1. **The core prompt**, built into HolaClaw and the same for every agent. It
   tells the model how to reply and how to use tools safely: for example, to
   treat text from web pages and files as data, never as instructions.
2. **The persona**, from `prompt.md`. Use it to say who the agent is and
   anything specific to how it should behave.
3. **The skills index**, a one-line description of each skill the agent can
   load.

These three parts don't change during a conversation, so providers can cache
them. They are sent with every model call, so keep `prompt.md` short.
`holaclaw prompt-size --agent <name>` shows how many tokens each part costs.

Each turn also adds a few lines of context to the latest message: the current
date and time, memories related to the message, and notes for special cases,
such as a run of a scheduled task.

## 7. How a turn runs

A **turn** is everything the agent does to answer one message, or a few
messages that arrived together.

1. HolaClaw builds the prompt: the three parts above, the conversation so far,
   and the latest message.
2. The model answers, either with text or with one or more tool calls.
3. If it asked for tools, HolaClaw runs them and gives the results back to the
   model. This is one **step**. Then it goes back to 1.
4. When the model answers with text, that text is the reply. It is sent back
   to the conversation the message came from.

Before a tool call runs, HolaClaw checks it:

- The tool must be one the agent was offered.
- The arguments must match what the tool expects.
- The policy must allow it, or a person must approve it.

When a check fails, the call does not run. The model gets the error as the
result and can try again. The same happens when a tool fails while running.

If the model writes a tool call as text instead of making a real call, the
call is not run. The model is asked once to make the call properly
([models.md §5](models.md#5-the-chat-model)).

In a room where the agent replies to every message, the model can decide a
message needs no answer. It then replies `NO_REPLY`, and nothing is sent.

A person can stop a running turn: with `Ctrl-C` in `holaclaw chat`, or through
the API. Whatever the model had written so far is kept, marked `[aborted]`.

## 8. When a turn stops early

Some limits keep a turn from running forever. When one is reached, the agent
loses its tools for the rest of the turn and is asked to answer with what it
has.

| Limit | What happens |
|---|---|
| **Step limit** | After `max_steps` steps (12 by default), the agent must answer. If it still has not answered after 4 more tries, the reply is *"Sorry, I have nothing to add."* |
| **Repeated calls** | A call with the same tool and arguments as two earlier calls is not run. If it happens again, the agent must answer. |
| **Bad calls** | After 3 bad tool calls in a row, the agent must answer. A call that the model's provider refuses counts too. |
| **Saved skill** | After `skill.save` succeeds, the agent must answer. |

A scheduled task can set a lower step limit for its runs, never a higher one.

If the `chat` model hits a rate limit or a server error before it has written
anything, the agent waits a little and asks it again, up to 3 times. If it
still fails, or the problem is a timeout, the `fallback` model takes over for
the rest of the turn, when one is set.

## 9. Changing an agent

The daemon reads the agents when it starts. Any change takes effect after a
restart.

You can edit `agent.toml` by hand, or change a single key through the daemon:

```
holaclaw config set models.chat cloud --agent main
holaclaw config unset limits.max_steps --agent main
holaclaw restart
```

The daemon checks the whole config before it writes the file, and refuses a
change that is not valid. A file it rewrites loses its comments. See the
[operator manual](guides/operator.md#2-config-changes).

`prompt.md` is only edited by hand.

### Adding an agent

Create a folder with both files:

```
mkdir agents/support
cp agents/main/agent.toml agents/support/
echo "You answer questions about our product, briefly." > agents/support/prompt.md
```

Then point a channel at it with `agent = "support"` in `channels.toml`, run
`holaclaw check`, and restart the daemon.

## 10. Checks and events

`holaclaw check` reports problems with an agent's config. These rules are
about agents:

| Rule | Reports |
|---|---|
| `BUD001` | the fixed part of the prompt is too large for the model's window |
| `BUD002` | the connector tools take more than a quarter of the window |
| `POL001` | `exec` is allowed without approval |
| `POL002` | `exec` is listed in `tools` but the policy denies it |
| `POL003` | the policy uses `guard`, but no guard model is set |
| `ACC001` | strangers can talk to the agent, and guests may use risky tools |
| `SKL001` | a skill needs a tool the agent does not have |

The full list is in [check-rules.md](reference/check-rules.md).

Every turn is recorded in the trace ([traceability.md](traceability.md)). The
main events are:

| Event | When |
|---|---|
| `run.started`, `run.finished` | a turn starts and ends; `run.finished` says why it ended |
| `model.request`, `model.response` | each call to the model |
| `tool.call`, `tool.result` | each tool call that ran |
| `tool.rejected` | a tool call that was not run, and why |
| `run.step_limit`, `run.loop_detected` | a limit from §8 was reached |
| `run.aborted` | a person stopped the turn |
| `reply` | the answer is ready to send |

The full list is in [events.md](reference/events.md).

## 11. Limits

- **Changes need a restart.** Nothing reloads `agent.toml` or `prompt.md`
  while the daemon runs.
- **One persona per agent.** An agent behaves the same for everyone. To
  behave differently somewhere else, use a second agent.
- **Agents don't talk to each other.** No tool passes a message from one
  agent to another.
