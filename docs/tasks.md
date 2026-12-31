# Tasks

Work the agent does detached from a conversation: now, at a set time, or on a
cron schedule. "Research X and get back to me", "remind me on Friday at 17:00
to send the invoice", "every weekday at 08:00, summarise my notifications".

Who may do what in a run is in [security.md](security.md). How tasks fit
the rest of HolaClaw: [ARCHITECTURE.md](../ARCHITECTURE.md#2-the-big-picture).

## Contents

1. [Concepts](#1-concepts)
2. [Creating, pausing and deleting a task](#2-creating-pausing-and-deleting-a-task)
3. [Schedules](#3-schedules)
4. [Runs](#4-runs)
5. [Delivery](#5-delivery)
6. [Status and lifecycle](#6-status-and-lifecycle)
7. [API and events](#7-api-and-events)
8. [Limits](#8-limits)

## 1. Concepts

| Term | Meaning |
|---|---|
| **Task** | A row in `tasks`: agent, name, prompt, schedule, delivery target, status. A row stays until its creator or an admin deletes it (§2). |
| **Schedule** | `now` (once, right away), `at` (once, at a time) or `cron` (recurring). |
| **Run** | One occurrence. The prompt is submitted as a user message to the task's session, under a new trace. Nobody wrote that message, so only the trace shows it (§7). |
| **Task session** | One per task, keyed `<agent>/task/<task id>`, with the task id as its session id. Every run of the task reuses it. |
| **Delivery** | Where a run's reply goes: the chat session the task came from, which sends it as it is. |
| **Creator** | The identity that created the task. Runs act as the creator. |

## 2. Creating, pausing and deleting a task

An agent manages tasks with five tools. Nothing in the config declares a
task: every one is a row created at runtime.

| | Create | Pause and resume | Delete |
|---|---|---|---|
| A user, through the agent | their own tasks | their own tasks | their own tasks |
| An admin, through the API or the CLI | no | any user's task | any user's task |

**`task.create`** takes `prompt` (required), `name`, and at most one of
`cron`, `at` and `in_minutes` (1 to 525600). None means now. `at` is a time
with its UTC offset, like `2026-01-31T09:00+01:00` (RFC 3339, seconds
optional): one with no zone is refused, because the person asking may not be
in the daemon's time zone. `cron` is read in the daemon's zone (§3), whose
offset the turn's `now` line shows. The model supplies text and a time only:

| | A task from `task.create` |
|---|---|
| Agent | the calling agent |
| Delivery | the calling session, always |
| Grants | none, so every `ask` in its runs is a deny (§4) |
| Cron | at most every 5 minutes |
| Active and paused tasks | at most 20 per user |

The reply tells the model the task id and its next run.

**`task.list`** takes nothing and lists the active and paused tasks the user
created, oldest first. Each one has its id, name, cron expression, next run
and the first 80 bytes of its prompt. A paused task is marked as `paused` and
has no next run. The list never shows another user's tasks.

**`task.pause`** takes the task `id` and stops a recurring task until you
resume it. Use it to skip your daily briefing while you are on holiday, for
example. Only an `active` task with a `cron` schedule can be paused. To stop
a task that runs once, delete it.

**`task.resume`** takes the task `id` and starts a paused task again, at its
next occurrence from now. The occurrences that passed during the pause are
not run, and they are not reported as missed.

**`task.delete`** takes the task `id` and removes the task, whatever its
status. It never runs again. The traces of its past runs stay (see below).

A user pauses, resumes and deletes only the tasks they created. Another
user's task is reported as unknown, as a missing one is.

The five tools are refused for guests and inside a task run.

### From the CLI

An admin manages any user's task, with the id that `holaclaw tasks list`
prints:

```sh
holaclaw tasks pause <id>
holaclaw tasks resume <id>
holaclaw tasks delete <id>
```

Each command does what the tool with the same name does. Use `tasks delete`
to clear the `done`, `failed` and `cancelled` tasks out of the list too.

### What a delete keeps

Deleting a task, from the agent or the CLI, always keeps its session and the
events of its past runs, so their traces stay readable. Nobody can delete
those with the task.

Neither pausing nor deleting aborts a run that is already going. After a
pause, that run finishes and delivers its reply. After a delete, it finishes
and delivers nothing. To stop that run, abort it through its session.

## 3. Schedules

**`now`** runs at the next tick of the scheduler. **`at`** must be in the
future and at most a year ahead.

**`cron`** takes five fields, minute, hour, day of month, month and day of
week:

- each field takes `*`, lists (`1,15`), ranges (`1-5`) and steps (`*/15`,
  `1-20/3`);
- months take `JAN`-`DEC`, days of week `SUN`-`SAT`, and `0` and `7` are both
  Sunday;
- `@hourly`, `@daily`, `@weekly` and `@monthly` are shortcuts;
- when both day fields are restricted, a day matching either fires, as in
  every cron;
- `0 9 31 * *` fires only in months that have a 31st;
- an expression that matches nothing in the next five years (`0 0 30 FEB *`)
  is refused.

Cron is read in the daemon's time zone and follows its wall clock across DST:
a time the spring change skips runs at the shifted instant, and a time the
autumn change repeats runs once.

## 4. Runs

The scheduler is one goroutine. It sleeps until the earliest `next_run`, a
minute at most, so a suspended host or a stepped clock is noticed. It claims
each due occurrence with a conditional `UPDATE`, so the same occurrence never
runs twice, and moves `next_run` to the following one.

**Overlap.** If the task's previous run is still going, the occurrence is
dropped, not queued, and `task.missed` records `reason=overlap`.

**Lane.** A run is a turn of a task-kind session, so it runs on the task lane:
at most 1 task turn per provider, beside 4 interactive ones. A busy task lane
never takes a chat's slot.

**What a run has:**

| | In a task run |
|---|---|
| Identity and role | the creator's |
| Policy | `policy.task` ([security.md](security.md)); `exec` is `deny` by default |
| `ask` | a deny: nobody is asked |
| Memory | none: no recall and no `memory.*` tools ([memory.md §7](memory.md#7-tasks)) |
| History | the task session: a recurring task's runs see the earlier runs, bounded by [compaction](context.md#4-compaction) |
| Skills | `skill.load`; `skill.save` and `skill.forget` are not offered |
| `react` | not offered: a run answers no message |
| `task.create`, `task.list`, `task.pause`, `task.resume`, `task.delete` | refused: a task can't manage tasks |
| `browser.do` | runs detached ([browser.md](browser.md)) |
| Steps | the agent's limit |
| A note | every run's prompt says it is a scheduled task: nobody is reading and nobody can answer, so it reports a result and doesn't greet or ask |

A task has no memory, so the agent writes whatever the task needs into the
prompt when it creates it.

A run cut short by a daemon stop goes back to the session's mailbox and is
replayed at the next start, like any interrupted turn.

## 5. Delivery

The reply is sent as the run wrote it. It becomes an assistant message of
the origin chat session, and it goes out through that session's channel or,
for a session opened over the API, as a `reply` event. No model retells it,
so a daily briefing arrives word for word. A run with an empty reply
delivers nothing.

- **Part of the conversation.** The reply is in the chat's transcript like
  anything the assistant said there, so the person can ask about it
  afterwards and the chat's model knows what they mean.
- **It names its task.** The message carries a `task` field with the task's
  id and name. The chat's model sees the name above the text, so you can ask
  "why did you send me this?" or "stop that one".
- **Untrusted stays untrusted.** If the run read anything untrusted, the
  reply is marked the same way in the chat, and the chat's model gets it
  wrapped ([security.md §7](security.md#7-untrusted-content)).
- **The chat counts as active.** A reply moves the chat's last-updated time,
  so `holaclaw chat --continue` opens the chat a task just wrote to.
- **Trace.** The `reply` event and the channel's send are in the run's trace.
- **A busy chat.** The reply waits in the mailbox like any message, and is
  sent when the running turn ends. It never lands in the middle of a turn.
  It goes before the messages that wait with it, which the next turn answers.
- **Not a native reply.** On a channel, it is a plain message: it answers
  no message of the conversation.
- **Reply to it to say which one you mean.** Results can follow each other
  with nothing between them, like "1.0.1 is available" one day and "1.0.2 is
  available" the next. If you then ask "does this fix it?", reply to the
  result you mean. The agent sees a quote of that result with its task and date
  ([sessions.md §6](sessions.md#6-replies-and-reactions)). Without a reply, it goes by the latest.

The target is fixed at creation and comes from a session row: a model can't
redirect a task's output.

A failed run is not told apart from a successful one yet: the turn's apology
is delivered as the result ([#17](https://github.com/ikitana/holaclaw/issues/17)).
An aborted run delivers nothing and emits no `task.finished`
([#18](https://github.com/ikitana/holaclaw/issues/18)).

## 6. Status and lifecycle

| Status | Meaning |
|---|---|
| `active` | armed, or recurring |
| `paused` | a recurring task that doesn't run until it is resumed (§2) |
| `done` | a one-shot task whose run was submitted |
| `failed` | a one-shot task whose time passed while the daemon was down, under `skip`; or a task whose cron expression no longer parses |
| `cancelled` | its creator was deleted, or it was cancelled before HolaClaw had a pause. It can't be resumed |

A one-shot task becomes `done` as soon as its run is submitted, before the run
finishes.

A task keeps its last status until its creator or an admin deletes it (§2).

**Missed runs.** At start, the daemon forgets the occurrences that came due
while it was down, arms the next one and emits `task.missed` with the count.
A one-shot task whose time passed becomes `failed`.

**Creators.** A disabled creator's tasks don't run: to the scheduler they are
in downtime. Enabling the creator handles the missed runs first, as a restart
does ([identity.md](identity.md)). Deleting the creator cancels their active
and paused tasks for good.

## 7. API and events

The API reads, pauses, resumes and deletes tasks. It doesn't create them. Every
endpoint needs the `admin` scope:

| Endpoint | |
|---|---|
| `GET /v1/tasks` | every task, newest first |
| `GET /v1/tasks/{id}` | one task |
| `POST /v1/tasks/{id}/pause` | pauses an active recurring task |
| `POST /v1/tasks/{id}/resume` | resumes a paused task |
| `DELETE /v1/tasks/{id}` | deletes a task, whatever its status |

A task carries its `next_run`, `last_run` and `last_trace_id`.

An unknown id answers `not_found`. Pausing a task that is not `active` or
that runs once answers `conflict`, and so does resuming a task that is not
`paused`.

Nobody wrote the prompt that starts a run. `GET /v1/sessions/{id}/messages`
and a session's `last_message` leave it out, so the task session's transcript
shows only the replies. To see what the model was sent, read the trace:
`GET /v1/traces/{id}` or `holaclaw trace`.

`holaclaw tasks list` prints what `GET /v1/tasks` returns, one task per line.
`holaclaw tasks pause`, `resume` and `delete` call the endpoints that change a
task (§2).

| Event | Trace | Attributes |
|---|---|---|
| `task.scheduled` | the creator's turn | `task`, `agent`, `schedule`, `delivery`, `next_run` |
| `task.started` | the run | `task`, `agent`, `trace`, `parent_trace` |
| `task.finished` | the run | `task`, `status` (`ok`), `delivery` |
| `task.missed` | the creator's turn, if any | `task`, `count`, `policy`, and `reason=overlap` for an overlap |

## 8. Limits

| | |
|---|---|
| Prompt | 8000 bytes |
| Name | 100 bytes, whitespace collapsed |
| `at` | at most a year ahead |
| Cron | at most every 5 minutes |
| Active and paused tasks per user | 20 |
| Task turns per provider | 1 |
