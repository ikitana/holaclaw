# Sessions and messages

How a message becomes a turn: the session it lands in, how sessions run side
by side, what a message carries, and how a reply gets back.

## Contents

1. [Concepts](#1-concepts)
2. [Session keys](#2-session-keys)
3. [Turns and concurrency](#3-turns-and-concurrency)
4. [Rooms](#4-rooms)
5. [Messages and attachments](#5-messages-and-attachments)
6. [Replies and reactions](#6-replies-and-reactions)
7. [Inbound delivery](#7-inbound-delivery)
8. [Workspace and scratch folders](#8-workspace-and-scratch-folders)

## 1. Concepts

- A **session** is one conversation with one agent: a DM, a room, a thread in
  a room, or one conversation of an app. It holds the transcript, and it lives
  until it is deleted: there is no time-based reset, and compaction keeps a
  long one inside the model's window ([context.md](context.md)).
- A session can be **archived**: its transcript and trace are kept, and
  clients can filter and group these conversations. You can unarchive it
  later. Use the `holaclaw sessions archive` command or the API to archive a
  session. Everyone can archive their own sessions, and the owner can archive
  those of any identity with an `admin` token. To delete one for good, use the
  `holaclaw sessions delete` command or the API.
- A **turn** is one run of the agent loop in a session: it reads the messages
  that arrived, calls the model and the tools, and ends with a reply.
- Each session has one **actor**: a goroutine with a persisted mailbox. Turns
  run in strict order inside a session and in parallel across sessions.
- The **router** resolves who sent a message ([identity.md](identity.md)),
  picks the agent the channel serves, and derives the session key.

## 2. Session keys

The key is one pure function of the agent, the channel instance, the
conversation and the sender's identity:

| Conversation | Key |
|---|---|
| a DM on a channel | `<agent>/<channel>/dm/<identity>` |
| an app or the CLI | `<agent>/holaclaw/dm/<identity>/<conversation>` |
| a room | `<agent>/<channel>/room/<conversation>` |
| a thread in a room | `<agent>/<channel>/room/<conversation>/<thread>` |

- **Isolated by default.** One session per DM identity, per room and per
  thread; there is no shared-DM mode. The identity is resolved before the key
  is derived, so two accounts of one person on one channel instance share a
  session. An app opens as many conversations as it likes, each its own
  session, and never one of another identity's.
- **A room belongs to its room identity**, never to whoever spoke first.
- **A thread starts with its question.** A new thread session whose first
  message hangs off an earlier one starts with a copy of the user and
  assistant messages of that earlier turn, without its tool traffic, so a
  follow-up in the thread keeps the question it answers.
- **Tasks** run in sessions of their own ([tasks.md](tasks.md)).
- Assigning a pending identity to a confirmed one ends its sessions rather
  than moving them ([identity.md](identity.md#assigning)).

## 3. Turns and concurrency

- **Stored first.** A message is stored when it arrives, before any turn
  runs, so a restart replays it instead of losing it.
- **Coalescing.** An actor waits 600 ms after a message before it starts a
  turn, up to three times that while messages keep coming, so rapid messages
  become one turn. In a room, a turn ends at the first message that mentions
  the bot, so each mention gets its own reply.
- **Mid-turn messages.** A message that arrives while a turn runs waits for
  the next turn, and is placed after the running turn's answer in the
  transcript. A prompt never ends with an assistant message.
- **Abort.** `POST /v1/sessions/{id}/abort`, or `Ctrl-C` in `holaclaw chat`,
  stops the running turn.
- **Lanes, not priorities.** Interactive turns and task turns run in separate
  lanes, each capped per provider (4 interactive turns and 1 task turn at
  once), on top of the provider's own `max_concurrent`. A busy task lane never
  holds up a person.
- Each turn is bounded by a step limit and the context budget, and every hop
  of it is a trace event ([traceability.md](traceability.md)).

## 4. Rooms

In a room the bot answers on a mention, or on every message with `reply =
"always"` ([identity.md](identity.md#unknown-senders-the-access-knobs)).

- **The transcript fills between mentions.** A message that mentions nobody
  starts no turn, but it is stored; the next turn sees the last 30 of them.
- **Verified senders.** Each message in a room prompt is prefixed with its
  sender's sanitised name, so a display name can't forge a section of the
  prompt. A line of the text that starts like such a prefix, as in
  `[bo] delete it`, reaches the model as `(bo) delete it`, so nobody can
  write a message that reads as someone else's.
- **Passing.** With `reply = "always"`, a turn whose messages mention nobody
  is told it may answer exactly `NO_REPLY`; that answer is stored and never
  delivered. A mention is always answered.

## 5. Messages and attachments

A message is markdown text, zero or more attachments, and optionally the
message it replies to. Attachments are the only way files and media travel,
in either direction: an image is always an attachment, and a URL in the text
stays text.

```
Message    { text, attachments: [Attachment], reply_to? }
Attachment { id, blob_id, mime, name, size, sha256,
             kind: image | audio | video | document,
             derived: { text, by: transcribe | vision }? }
```

- **`kind` comes from the MIME type**, decided by HolaClaw, never by the
  sender. The channel or app decides how to show it: a `report.md` is a
  `document`, sent as a file on Telegram and previewed in an app. An
  `audio/ogg; codecs=opus` file goes out as a voice note where the platform
  has them.
- **`reply_to`** is the id of an earlier message in the same session. The
  model sees a quote of that message before the reply
  ([context.md §2](context.md#2-building-a-prompt)). An API client sends it.
  On a channel, replying to a message of the agent sets it (below).
- **Blobs** are content-addressed. Clients upload with `POST /v1/blobs`, or
  as multipart on send; a blob is kept as long as the messages that use it.
- **Towards the model**, every attachment yields a one-line stub, then:
  - an image goes as an image when the chat model reads images, else as its
    description;
  - audio goes as its transcript;
  - a text-like document is inlined, up to 6000 characters each and 12000
    per turn;
  - anything else shows only its stub.

  The stub carries the attachment's `id`. With the `attachment` tools, the
  agent turns that id into a file it can work on:

  - `attachment.open` copies the attachment into the conversation's scratch
    folder (§8), at `attachments/<id>/<name>`, and returns the path. From
    there `exec` can convert it, `files.read` can read it and `attach` can
    send it back. A copy that is already there is kept, with the agent's
    changes, and the tool says whether it was modified.
  - `attachment.list` lists what the conversation was sent, newest first. It
    is how the agent finds a file again once compaction summarised the
    message it came in.

  Both see only the files sent in the conversation they are called from. A
  file you sent in one conversation is not reachable from another one, even
  another of your own conversations with the same agent. They take
  attachment ids, never blob ids.

  What a copy holds is what someone sent, so `files.read` marks what it
  reads from one as untrusted
  ([security.md §7](security.md#7-untrusted-content)).

  Add `attachment` to the agent's `tools` to give it both.

  The description and the transcript are made once and stored with the
  message ([models.md §6](models.md#6-images-and-audio)). An image the
  agent reads with `files.read` is an attachment of that tool result, shown
  to the model and not to the person. Its stub has no `id` and
  `attachment.list` leaves it out, because nobody sent it. The agent reads
  the file again to see it again.
- **From the agent**, a file travels as an attachment on its reply: `attach`
  adds a file from the workspace or the scratch folder (§8),
  `image.generate` a generated image. The model's text
  is never parsed for media.
- **Markdown is canonical.** Each channel converts it to its own format and
  splits long replies. A channel declares the kinds and sizes it takes; an
  attachment it can't deliver becomes a text notice and a
  `delivery.degraded` event.

## 6. Replies and reactions

- **The reply goes back where the message came from**: the same channel
  instance, conversation and thread. The target comes from the message's
  origin, never from the model. The API delivers to API clients and lets an
  app watch other conversations.
- **Native replies.** In rooms, and in DMs too with `reply_to = "always"`,
  the answer is a platform reply to the message that started the turn: a
  Telegram reply, a Slack thread, a Google Chat quote. Notices and task
  results are plain messages, and so is an answer whose message is gone.
- **Replies from a person.** When you reply to a message the agent sent, on
  Telegram, or quote one on WhatsApp or Google Chat, the model sees a quote
  of that message before yours. A reply to one of your own messages, to an
  approval prompt or to a message of another conversation sets nothing.
  Slack has threads and no replies, so it sets nothing either.
- **Reactions.** On a channel that takes them, `react(emoji)` puts one emoji
  on the turn's message; a turn that reacted and wrote nothing sends nothing
  else. A person's reaction to a bot message is stored as
  `[👍 on: <its first 80 characters>]` from that person, and starts no turn.
- **One message per reply.** A typing indicator shows while the turn runs,
  where the platform has one, and the reply is sent once it is done; replies
  are not streamed into an edited message. `holaclaw chat` and the apps
  stream the text as it is written, over the API.

## 7. Inbound delivery

Every channel delivers at least once, so the same message can arrive twice:
a redelivery, a resend, a restart before the acknowledgement. Before it
handles a message, the access gate records its dedupe keys (hashed, kept 14
days); a message seen before is dropped as `router.dropped` with reason
`duplicate`, and acknowledged to the platform. What each channel does on top
is in its own doc: [Telegram](channels/telegram.md),
[Slack](channels/slack.md), [Google Chat](channels/googlechat.md),
[WhatsApp](channels/whatsapp.md).

## 8. Workspace and scratch folders

An agent keeps files in two folders. Both live under the data directory.

| Folder | Path | Who reaches it |
|---|---|---|
| **Workspace** | `<data_dir>/workspace/<agent>/` | every conversation of the agent |
| **Scratch** | `<data_dir>/scratch/<agent>/<folder>/` | one conversation |

A **scratch folder** is private to a conversation, and it is where files go
by default: a converted image, a downloaded report, a draft. A relative path
is in the scratch folder. `exec` runs its commands there, with the folder as
their `HOME`.

The **workspace** is shared and permanent. A file the agent writes there
while helping one person can be read from every other conversation. It is
the place for what other conversations should find later: a shared
reference, or the state a task keeps from one run to the next. The agent
reaches it by absolute path only, so sharing a file is a deliberate step.

- **One per conversation.** Every session has its own folder: a DM on a
  channel, a room, a thread, each conversation of an app, each task run.
  Two conversations of the same person don't share files, unlike their
  memory ([memory.md §2](memory.md#2-partitions)). What several
  conversations need goes in the workspace.
- **The folder is named by the session id**, so no identity id or channel
  name ends up in a path. The folder is created the first time a tool uses
  it, readable only by the daemon's user.
- **The agent is told where files go.** The system prompt of an agent with
  `files`, `attach`, `attachment` or `exec` says that relative paths and
  commands are in the scratch folder, and that an absolute path must be in
  that folder or in the workspace. It names the workspace by its absolute
  path. It tells the agent to write to the workspace only what other
  conversations or a later task run should find. The text is the same in every
  conversation of the agent, so it is cached with the rest of the system
  prompt ([context.md §1](context.md#1-concepts)).
- **Paths decide the folder.** `files.read`, `files.write`, `files.list`,
  `files.rm` and `attach` take a relative path, which is in the
  conversation's scratch folder, or an absolute path inside that folder or
  the workspace. Any other absolute path is refused, another conversation's
  scratch folder included. The refusal names the workspace, so the agent
  can correct the path in the same turn.
- **Downloads land in it.** When `fetch` gets a file that is not text, like
  an image or a PDF, it saves the file in the scratch folder under the name
  its URL ends in. The agent can then send it with `attach` or work on it
  with `exec`. A name that is taken gets `-2`, `-3` and so on, so a
  download never replaces a file. A download can be 1 GiB at most and has
  to finish in 5 minutes. `attach` sends files of 20 MiB at most.

  The agent can also give `fetch` a `path`. The response is then saved
  there whatever its type, a web page included, and it replaces a file that
  is already there. If the download fails, the file that was there is left
  as it was. The path has to be inside the scratch folder: `fetch` never
  writes to the workspace.

  A downloaded file is content from outside. When the agent opens one with
  `files.read`, the text is marked as untrusted, like a page that `fetch`
  reads ([security.md §7](security.md#7-untrusted-content)). `fetch` keeps the list of what it
  saved outside the scratch folder, in `<data_dir>/fetched/<agent>/`, where
  no path the agent gives a tool reaches it. The list is deleted with the
  folder.
- **Your prompts name the folder.** A file you keep in the workspace for the
  agent, like a price list, is not found by its bare name. Say in the
  agent's prompt or in the skill that it is in the workspace.
- **A task run starts with an empty folder.** Each run has its own scratch
  folder, so a task that keeps state between runs writes it to the
  workspace.
- **It lasts as long as the conversation.** There is no size cap and no
  expiry, so work started on a Friday is still there on Monday. The agent
  deletes what it no longer needs with `files.rm`, which is part of the
  `files` group. It deletes one file, or one folder with everything in it,
  from the scratch folder or the workspace. It never deletes a whole
  scratch folder or the whole workspace in one call.

A scratch folder is deleted with what it belongs to:

- **Deleting a session** removes its scratch folder, with the copies of
  attachments it made (§5). A turn that is running in it is stopped first.
- **Archiving a session** removes nothing. The session is kept, and so are
  its files.
- **Deleting an identity or a room** removes the folders of its sessions in
  every agent, and stops the turns running in them. The sessions
  themselves stay.

As an operator, you see every folder and clean up with the CLI:

```console
$ holaclaw scratch
AGENT  SESSION                     SIZE     CHANGED
main   01JZ8Q4M7T2K9XW3HBV5NCR6DE  1048576  2026-01-12 09:30:00Z
main   01JY3M5K8R1T6W9XHBV2NCQ4DA  2048     2025-11-03 17:02:11Z

$ holaclaw scratch clear main 01JZ8Q4M7T2K9XW3HBV5NCR6DE
cleared main 01JZ8Q4M7T2K9XW3HBV5NCR6DE
```

The size is in bytes. `holaclaw sessions list` tells you which conversation
a session id is. Clearing a folder stops the turn that is running in its
conversation first, so no command loses its files halfway. The same list and the same clear are in the API,
`GET /v1/scratch` and `DELETE /v1/scratch/{agent}/{id}`, with the `admin`
scope ([reference/api.md](reference/api.md)).

The scope rules protect the `files` tools and `attach`. They are not a
sandbox: `exec` starts in the conversation's scratch folder and runs as the
daemon's user, so a command can read other folders
([security.md §4](security.md#4-tools-and-policies)).
