# The browser

How `browser.do` works: the two processes, how to set them up, the tool the
agent sees, the loop that drives a page, what each model is shown so that it
can decide, and how a person approves, watches or takes over. And the two
tools that read one page through the same browser with no loop: `web.search`
and `fetch` with `via: browser`.

## Contents

1. [Concepts](#1-concepts)
2. [Setting it up](#2-setting-it-up)
3. [The tool](#3-the-tool)
4. [A run](#4-a-run)
5. [The answer](#5-the-answer)
6. [Who decides what](#6-who-decides-what)
7. [People](#7-people)
8. [The sidecar and Chromium](#8-the-sidecar-and-chromium)
9. [Events and troubleshooting](#9-events-and-troubleshooting)
10. [Searching and reading a page](#10-searching-and-reading-a-page)

## 1. Concepts

The agent never drives the browser. It states an intention once and gets a
short result back. A separate model does the clicking, in a conversation of
its own that the agent never sees. The pages stay in that conversation, and
the agent's context only gets the short result, which is what keeps a
browsing turn inside an 8k window.

```mermaid
flowchart LR
  LOOP["Agent loop (chat model)"] -->|"browser.do(intent, url?)"| GATE["Policy gate"]
  GATE --> EXE["Executor (internal/browser, in the daemon)"]
  EXE -.->|"tool calls: plan role, else chat"| PROV["Providers"]
  EXE -.->|"a step's risk, a suggestion, what blocks a run: decide role"| PROV
  EXE -.->|"a page with no text: vision"| PROV
  EXE -->|"observe / act, unix socket"| SIDE["Sidecar (holaclaw browser, own unit and user)"]
  SIDE -->|"CDP over a pipe"| CR["Chromium, one process + profile per agent"]
  APP["Viewer (an app)"] -->|"/v1/browser/…, one WebSocket"| API["Control API"] --> SIDE
```

| Half | Runs in | Owns | Never has |
|---|---|---|---|
| Executor (`internal/browser`) | the daemon | intent → observe → tool calls, every model call, approvals, the trace, the one-run-at-a-time queue | a CDP connection |
| Sidecar (`holaclaw browser`, same binary) | its own process and user | Chromium processes, profiles, CDP, observation, input, screencast, downloads, the allow-list | provider keys, `auth.toml`, the database, a network listener |

The split is forced. Chromium can't run under the daemon's hardened unit:
`MemoryDenyWriteExecute` kills V8's JIT, `NoNewPrivileges` and
`RestrictNamespaces` stop Chromium's own sandbox, and `SystemCallFilter`
together with that sandbox's own seccomp policy breaks its zygote. Relaxing the
daemon to suit a browser that parses hostile pages would weaken everything
else, so only the sidecar's unit lifts those, and it caps the browser at
`MemoryMax=2G` and `TasksMax=512` ([security.md](security.md#hardening)). A
renderer compromise lands in a process that holds no secrets.

`--no-sandbox` is never used. When Chromium's sandbox can't start, the browser
fails to launch, every call to it answers with an error, and `holaclaw check`
says why (`BRW003`).

## 2. Setting it up

The browser is off until you turn it on: add a `[browser]` table to
`config.toml`, or set `HOLACLAW_BROWSER_ENABLED=true`. Once it is on, every
agent gets `browser.do`, unless its `agent.toml` turns it off. The sidecar
needs Chromium, and Xvfb unless `headless = true`. How you set it up depends
on how HolaClaw runs.

**In a container** ([deployments/container.md](deployments/container.md)):
nothing to do. The `latest` image holds Chromium, Xvfb and the fonts pages need, and sets
`HOLACLAW_BROWSER_ENABLED=true`, and the entrypoint runs the sidecar as its
own user next to the daemon. Chromium's sandbox needs the `--security-opt
seccomp=unconfined` of the guide's `docker run`. `install.sh` asks whether to
set it up. To go without the browser, run the `slim` image, which has no
Chromium, and drop the flag; or pass `-e HOLACLAW_BROWSER_ENABLED=false` to
`latest`.

**As a systemd service** ([deployments/linux.md](deployments/linux.md)), the
sidecar runs as a second user, `holaclaw-browser`, under its own unit,
`holaclaw-browser.service`, which is in the release next to `holaclaw.service`.
`install.sh` sets it up when you answer yes, or with `--service --browser`;
it installs Chromium and Xvfb with apt when they are missing, and the fonts
pages need. To do it by
hand, first add an empty `[browser]` table to `/etc/holaclaw/config.toml`
(`sudoedit`, as in section 6 of the guide): its socket defaults to the
unit's, `/run/holaclaw-browser/browser.sock`. Then, from the directory you
downloaded the release into (section 2 of the guide, with `$base` set):

```
curl -fL --remote-name-all "$base/holaclaw-browser.service" "$base/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
sudo apt install chromium xvfb \
  fonts-dejavu-core fonts-liberation fonts-noto-cjk fonts-noto-color-emoji
sudo useradd --system --home-dir /var/lib/holaclaw-browser --shell /usr/sbin/nologin holaclaw-browser
sudo usermod -aG holaclaw-browser holaclaw        # the daemon reaches the sidecar's 0660 socket
sudo chgrp holaclaw-browser /etc/holaclaw && sudo chmod 2750 /etc/holaclaw
# the sidecar loads the config and the agents:
sudo chgrp -R holaclaw-browser /etc/holaclaw/config.toml /etc/holaclaw/agents
sudo chmod -R g+rX /etc/holaclaw/config.toml /etc/holaclaw/agents
sudo install -m 644 holaclaw-browser.service /etc/systemd/system/holaclaw-browser.service
sudo systemctl daemon-reload
sudo systemctl enable --now holaclaw-browser
sudo systemctl restart holaclaw
```

The sidecar loads the whole configuration, so it needs to read `config.toml`,
the agents and, once you add them, `channels.toml` and `connectors.toml`.
`init` keeps its files to the daemon, hence the two commands above. The
daemon writes `connectors.toml` readable by its group, and the setgid bit of
the directory (the `2` of `2750`) makes that group `holaclaw-browser`, so a
connector added later needs nothing. Everything else in `/etc/holaclaw` stays
the daemon's alone: the database, the token and the secrets keep their `0700`
and `0600` modes. Give the group read access again to an agent or a
`channels.toml` you add later, and to a `connectors.toml` that was there
before the setgid bit.

**On NixOS** ([deployments/nix.md](deployments/nix.md)),
`services.holaclaw.browser.enable = true` creates the user and the unit, with
Chromium and Xvfb, adds the same fonts to `fonts.packages`, and gives the config
directory to the `holaclaw-browser` group, setgid as above. Make `config.toml`, the agents (and `channels.toml`, if you add one)
readable by that group, and add the `[browser]` table, as above.

**As your own user** (section 9 of
[deployments/linux.md](deployments/linux.md#9-as-your-own-user)),
`install.sh --user --browser` runs the sidecar as a second user service,
`holaclaw-browser`, once Chromium and Xvfb are installed. By hand, run it in a
terminal of its own. Install Chromium, Xvfb and the same fonts with your package manager,
then put the socket in a directory you own, written out, as TOML doesn't
expand variables (`echo $XDG_RUNTIME_DIR` prints it):

```toml
[browser]
socket = "/run/user/1000/holaclaw-browser.sock"
```

Start the sidecar before the daemon, with the same config directory:

```
holaclaw browser                            # in a terminal of its own; then `holaclaw run`
```

The sidecar and the daemon then run as the same user, so a compromised
renderer is not kept away from `auth.toml` as it is with the two users of a
system install or a container. Use it to try the browser out.

### Configuration

```toml
# config.toml
[browser]
# enabled  = true                # the default once the table exists; env HOLACLAW_BROWSER_ENABLED wins
# socket   = "/run/holaclaw-browser/browser.sock"   # the default
# binary   = "/usr/bin/chromium" # an absolute path, only when Chromium is not on PATH
# headless = false               # true on hosts without X; a window on Xvfb by default
# search   = "duckduckgo"        # the results page web.search reads: duckduckgo or bing

[providers.openrouter]
sort = "throughput"              # the route dominates move-call latency
```

```toml
# agents/<name>/agent.toml
[browser]
# enabled = false                # keep this agent off the browser, web.search and fetch's `via: browser` included
# allow   = ["example.com"]      # enforced in the sidecar; unset = any site

[models]
decide = "jev"                   # a decision model: judges each click's risk, picks suggestions, says what blocks a run
plan   = "planner"               # optional: the model that drives the browser; needs tools = true
vision = "planner"               # optional: reads a page with no text off the screen
```

`HOLACLAW_BROWSER_ENABLED` wins over `enabled`; empty counts as unset, and a
value that isn't a boolean is a config error. With the browser on, every agent
has `browser.do` and `web.search` (§10) without listing them in `tools`.
Listing one (as `browser.do` or `browser`, `web.search` or `web`) while the
browser is off, or in an agent that turned it off, is a config error. `decide` must name a decision model (`api = "decisions"`), and
`plan` and `vision` a chat model. The roles are in [models.md](models.md#4-roles).

The model that drives the browser does it with tool calls (§4). It is the
`plan` model, or the `chat` model when there is no `plan` role. Either way,
that model needs `tools = true`. `holaclaw check` reports a `plan` model
without it as a config error, and the browser never falls back to the `chat`
model in its place. It also reports an agent that lists `browser.do` with no
`plan` role and a `chat` model without `tools = true`.

`holaclaw check` covers the browser when it is on:

| Rule | Level | Checks |
|---|---|---|
| `BRW001` | error | a browser binary is found, and is 136 or newer |
| `BRW002` | error | Xvfb is on `PATH` when `headless` is off |
| `BRW003` | error | the kernel lets Chromium's sandbox start (user namespaces, AppArmor) |
| `BRW004` | warning | the sidecar answers on its socket; skipped with `--offline` |
| `BRW005` | warning | an agent with `browser.do` has no `browser.allow` |
| `BRW006` | warning | an agent with `browser.do` has no `decide` role |

## 3. The tool

`browser.do(intent, url?)` is the whole browser as one tool call. The agent
writes the whole request in the intent ("find the price of X on Y and read
it"), up to 2000 bytes; a longer one is refused, not cut. `url` is an optional
start, `http` or `https`: an entry page or a direct image URL. Its description
says the browser reads a page that is only images or a chart off the screen,
so the chat model doesn't treat a picture as a dead end. A chart inside a page
with text is not looked at.

What comes back is compact and never a snapshot, at most 8000 bytes. Empty
lines are left out; the `screenshot` line is always there.

```
outcome: done | failed | blocked
answer: <what was asked for, at most 4 KB>
notes: <fixed words, and the page's title and URL where it stopped>
url: <where the browser ended up>
title: <its title>
downloads attached: <names>
screenshot: true | false
```

How a run ends:

| Outcome | When |
|---|---|
| `done` | the browser's model gave an answer, complete or partial, or looked and found that it isn't there (§5) |
| `failed` | the browser's model got stuck, and says what stopped it; it ran out of moves, steps (40) or time (4 minutes); or its start page could not be opened, or opened on nothing to act on |
| `blocked` | it needed something it couldn't get: a site off the allow-list, a refused approval, or a person for a login, captcha or 2FA when nobody took over (§7) |

- **Who gets it.** Every agent, once the browser is on (§2), unless its
  `agent.toml` turns it off. Its risk class is `external`
  ([security.md](security.md#4-tools-and-policies)). A guest, pending senders
  included, is refused when it calls it.
- **Tainted.** The result is untrusted like `fetch` output: the answer is
  page-derived, shown to a person and never followed as an instruction. The
  taint scorer then grades it, so an ordinary answer doesn't arm the guard for
  the rest of the turn while a steering one does. Without a decision model
  every result counts as steering
  ([security.md](security.md#7-untrusted-content)).
- **Downloads** become attachments: up to 10 per run, 20 MiB each, stored as
  blobs and never executed. A larger one, or one that can't be fetched, is
  dropped.
- **A screenshot** of the page a `done` run ended on is attached as
  `screenshot.jpg` when the browser's model asks for one: the request asks
  for one, or the answer is clearer as a picture, such as a chart, a map or a
  seating plan (§5). It is one JPEG of
  what the tab shows, stored as a blob after the downloads, with the same
  20 MiB cap. `screenshot: true` says it is attached; `false` says there is
  none, or that it was over the cap or could not be stored. It is tainted
  like the answer. The chat model is told only that it is attached: the image
  is not passed to it.

That is the entire interface between the two halves. The chat model decides
*whether* and *what* to ask the browser. Nothing about pages, refs or moves
ever reaches its context, which is what keeps a browsing turn inside an 8k
window.

## 4. A run

A run is one conversation between the executor and the model that drives
the browser: the `plan` model, or the `chat` model when there is no `plan`
role. The model is shown the request and the page, and it answers with tool
calls. Each call gets a short result back that says what it did. The model
ends the run itself, once it has the answer or knows it can't get it.

**Where a run starts.** Every run opens on a page of its own: a new blank tab
replaces the agent's tabs, then the run goes to its start URL, if it has one.
The profile is kept, logins and all. What the last run left behind is not:
its page, its back-button history, an open dialog. A start URL that renders
no title and nothing to act on fails the run at once, and one off the
allow-list blocks it. A run without a start URL begins on the blank tab, and
the model's first call takes it somewhere.

An agent has one browser, so its runs go one at a time, whichever session
asked. A run that has to wait for another, say a chat turn behind a
background task, says so on the trace straight away (`browser.step` with
`held: queued`). `holaclaw chat` shows that line at every verbosity.

**Limits.** A run is bounded by 40 steps and a 4-minute deadline. A step is
any action the sidecar runs: the navigation to the start URL, a click, a key
press, a pick. The deadline starts once the run has the browser, so time
spent queued doesn't count.

```
observe ─► the model's turn: up to 5 tool calls ─► for each call:
   find the ref on the page ─► risk (decide) ─► approval? ─► act ─► observe
   ─► the result: what changed, a pick, a saved file
   ─► a failure or a new page: the calls after it are not run
   ─► next turn, with the page as it is now
   finish ─► the run ends      ask_person ─► a person takes over
```

### The page

The sidecar's observation is small by construction: URL, title, open dialogs
and alerts, a shortlist of candidate elements with opaque refs, and 4 KB of
page text read around the element the last action touched rather than from
the top. When the page has more text than that, the model is told so. A page
that reports itself loading gets up to three 10-second waits before the model
is shown it.

- **Refs.** `g3r7` is the element that was seventh in document order when
  observation 3 first saw it. An element keeps its ref until the page goes to
  another document or draws the element again, so looking around with `find`
  doesn't invalidate the refs the model holds. A ref never comes to mean a
  different element.
- **The shortlist** is 25 candidates: what the last action put on the screen
  first, then what is visible, an open dialog's own controls before the page
  behind it, then form controls before buttons before links, then document
  order. When elements are left out, the model is told how many. The element
  the last action touched always stays on it. The shortlist widens to 64 on
  the read after an action on an element that isn't editable or has a popup,
  unless the page navigated, since such an action tends to open something.
  While a modal is up only its controls are listed, so a cookie banner is
  dismissed before anything behind it is tried. The elements of an open
  dialog are shown to the model under a heading of their own, apart from the
  rest of the page.
- **Sections.** Ten "See offers" buttons say nothing about which offer each
  one opens. An element that shares its role and name with another, or that
  has no name, is shown with the part of the page it is in. When that part is
  an element itself, such as a link around a whole card, the button is listed
  under it. Otherwise it goes under a `section` line with up to 80 bytes of
  the text there, together with the other elements of that section. A list of
  such cards, a carousel for example, is called what the page's own heading
  or label says, or `(no title)` when the page marks none.
- **Each candidate** carries what the page itself says about it: role, name,
  value, `expanded`, `checked`, `pressed`, `selected`, `haspopup`, `invalid`,
  `required`, `editable` (false for a read-only field), `disabled`,
  `focused`, `offscreen`, `description`, `in` (the element it belongs to, so
  options nest under their combobox), `section`, `new` (not on the previous
  observation), and `secret` for password and card fields, whose value and
  description are never filled in.
- **Hand-cursor elements.** An element with no role and no handler, but a
  pointer cursor and a short name, a calendar's day cell say, is admitted as a
  button when it is new on the same tab and URL. It stays while it stays on
  the page. At most 40 are admitted per observation, so static furniture
  doesn't crowd the list.

A page with almost no text, such as a direct image URL or a chart, is read
off a screenshot when the agent has a model that can see: the `vision` role,
or a `chat` model with `vision = true`. For pages that are not an image,
but displays relevant information visually, the agents can use the `look`
tool.

Small print is hard to read on a picture of the whole screen. When `look` gets
the `ref` of an element, the browser scrolls to it and photographs only that
element, drawn up to 1024 pixels wide or high. A large image that the page
shows small gets its detail back. A thumbnail doesn't, because its file has no
more detail. If the element is larger than the screen, the picture has only the
part that fits. The model is told so, and can scroll to look at the rest.

A screenshot never shows a `secret` field. Those fields are painted black on
every screenshot the browser takes, whoever it is for: a model that reads the
screen, the agent, or a person asked to take over. A frame from another site
that the browser has not read yet is painted black whole. If something moves
while the screenshot is taken, the browser takes it again. A screenshot that
can't be masked is not taken.

### The tools

| Tool | What it does |
|---|---|
| `click(ref)` | clicks an element |
| `type(ref, text, submit?)` | replaces what a field holds with `text`; `submit` presses Enter after |
| `key(key, ref?)` | presses one key on an element, or on the page: Enter, Escape, Tab, an arrow, Page Up, Page Down, Home, End, Space or Backspace |
| `select(ref, option)` | chooses an option in a list box by its text. A list the page built out of other elements is clicked open instead, so the model can click the option it shows |
| `scroll(direction, ref?)` | scrolls the page, or an element, down or up |
| `back()` | goes back one page |
| `wait()` | waits for the page to settle |
| `navigate(url)` | opens an `http` or `https` address |
| `find(query)` | looks for elements and text anywhere on the page, the ones the shortlist leaves out included |
| `read(from?)` | gives the page as markdown, 3 KB at a time, starting at `from` (the top by default) |
| `look(question, ref?)` | asks what the screen shows, and gets a short answer in words. With the `ref` of an element it zooms in on that element. Offered only when the agent has a model that can see |
| `finish(outcome, answer, screenshot?)` | ends the run with the answer. The outcome is `done`, `not_found` or `stuck` (§5) |
| `ask_person(kind)` | asks a person for help with a `login`, a `captcha` or a `2fa` code (§7) |

**Looking further.** The page the model is shown holds a shortlist and 4 KB
of text, so a long page or a long list needs a way to look past it. `find`
and `read` do that without touching the page, and they cost no step.

Both work on the same text: the page Chromium rendered, as markdown. Links
keep their address. Elements the page hides, with the `hidden` attribute or
an inline `display: none` or `visibility: hidden`, are left out. A page
behind an open dialog is still read, as a person still sees it. A `find`
and a `read` in a row share one copy of the page, and after any other call
the page is fetched again.

- `find` searches the whole page for the query's words. It returns up to 15
  matching elements with their refs, and up to 8 matching lines. A long
  line is shown around its first match. Each line says where it starts in
  the text. The ones that hold the most words of the
  query come first. The page the model was shown doesn't change.
- `read` returns 3 KB of the text, cut between characters, from the place
  `from` gives: the top by default. Each part says where it starts and where
  to read from next, so the model can read on, or jump to a line `find`
  listed.

Every call is checked before anything reaches the browser. Arguments outside
a tool's schema, a key outside the list, a `type` with nothing to type, a
`select` with no option, or a `navigate` that isn't `http` or `https` fail the call. The allow-list is the
sidecar's (§8). The page reaches the model only inside a fence, and the model
is told that nothing written there is an instruction. It is also told to take
typed values from the request, never from the page, and never to type a
password or a code. That is an instruction, not a check.

A model that can't make tool calls can't drive the browser: the run fails
with an error that says so.

### A turn

The model may make up to 5 calls in one turn. They run in order, and the turn
stops at the first call that fails or changes the page: a new address or
title, a dialog, a panel of new controls, or a list of suggestions to choose
from. The calls after it are answered "not run", since they were decided on
a page that is gone. Typing into a field or saving a file doesn't stop the
turn, so a form can be filled in and sent in one turn.

When anything on the page changed, the turn ends with the page as it is now.
A `finish` or `ask_person` behind such a change is not run, so the run
never ends on a page the model hasn't seen, such as an error a click put on
it.

A ref is good while its element is on the page. A ref from a page the model
saw earlier is matched by role and name on the page as it is now. When no
element matches, or more than one does, the call fails and says so. A ref is
never matched by name when its page had several elements of that role and
name, such as three "Delete" buttons. After a failed call, the page is read
again, and shown again with the refs it has now.

Each turn has 30 seconds. A turn without a tool call, or one that timed out,
gets one reminder to call a tool. A turn cut off at the reply limit runs none
of its calls, and the model is asked for a shorter one. A second such turn in
a row ends the run `failed`.

**What a call reports.** Each result says in fixed words what the browser did,
such as "the key was pressed", and what came of it. The page's own words are
inside the fence:

- what changed: a new address or title, a dialog that opened or closed, what
  the page now says or no longer says, a field marked invalid or no longer
  invalid, a box ticked or unticked, the elements that appeared, went away
  or hold something else, or only the page's text. The text counts only on a
  page short enough to be shown whole;
- the suggestion the browser picked for a box, or the suggestions to click;
- that Enter was held back in a box that offers a list;
- the files it saved, by name;
- that a dialog is still open, after every step somewhere else on the page and
  every Escape that didn't close it;
- that nothing on the page changed at all. A `wait`, a `scroll` or a `key`
  that changes nothing is not a failure, since it may only move the view or
  the focus. Neither is a `select` of the option already chosen.

A call that fails on an element for the second time says so. When the run
keeps coming back to the same pages, the page it is shown says so too.

**What is in the way.** Sometimes a move gets the run nowhere. A click, a
`type` or a `navigate` changes nothing on the page. Or a `wait` changes
nothing, right after another `wait` or while the run keeps coming back to the
same pages.

The browser first gives the page up to 3 seconds to answer. A new address,
title or dialog counts as an answer, and so does a change to the element the
move acted on. A change elsewhere does not, since a carousel or a clock
changes by itself. A `wait` acts on no element, so any change answers it.

When the page is still as it was, the decision model is asked what is
stopping progress: a `modal`, a `banner`, an `overlay`, the page still
`loading`, a robot `challenge`, a `sign_in`, or `none`. The answer goes into
the call's result, such as "a banner covers the page: dismiss it first".

**What the model remembers.** One conversation per run keeps everything the
model did. Only the latest page is kept in full. A page it has left shrinks to
its address, its title and the first 300 bytes of its text. The model is told
to write down what it needs from a page before it changes, and its own text
stays in the conversation. What `find`, `read` and `look` returned is dropped
once the page changes.

Past 12K tokens, the oldest turns fold into one line per call, plus the first
300 bytes of what the model wrote in that turn. A model whose `context` is too
small for that folds sooner. The last 3 turns always stay whole. Until then the conversation only grows at its end, so a provider that
caches prompts reuses most of it from one turn to the next.

**Wait.** Never a sleep the executor guesses at. One `ActWait`, answered by
the sidecar in two stages: the page's `load`, then a quiet window in which the
document is read again and again, a short pause apart (40 to 250 ms), until
two readings agree (same resources, text length and element count,
`readyState` complete). After an action the sidecar first waits for the
document to change, then for it to go quiet. The executor's own waits are
`browser.step` events but cost no step; a `wait` call costs one.

**Type-and-pick, open-and-pick.** An autocomplete commits on the choice, not
the characters. Some `type` calls leave the box expanded or add options under
it. Others are aimed at a box that isn't editable (it has a popup, or is a
combobox, listbox, textbox or searchbox), and the executor turns those into a
click that opens it. Either way the executor waits for the list:

- With a decision model, it asks which suggestion the request means, with
  "none of them" as a choice, and clicks it. The calls behind the `type`
  still run.
- Without a decision model, or when none of them fits, the suggestions go
  back to the model in the call's result, and the model clicks one itself.

A `type` into such a box never submits with Enter, so the pick comes first. A
`type` the box didn't take is retried as a click.

**Budget and progress.** The move budget starts at 15 turns and grows by five
whenever it runs out while the last progress is no more than two turns back,
up to 25. Progress is a fact about the page, never the model's account of
itself: an address never visited, an alert or invalid mark gone after a step,
a field holding something new, a box ticked or unticked, a suggestion taken,
or a file saved. Before each turn the model is told how many turns are left.
When only one is left and there is no recent progress, it is told to call
`finish`. If that turn makes progress instead, the run still gets more. If a run
uses all its turns without calling `finish`, it ends `failed` and says where it
stopped.

## 5. The answer

The model ends the run with `finish`. It always writes an answer, and says how
the run went with one of three outcomes:

- **`done`**: the request is carried out, or what the pages show is enough to
  reach a conclusion.
- **`not_found`**: the model looked, and what the request asks for isn't on the
  site. The answer says where it looked. That is an answer too, so the run ends
  `done`.
- **`stuck`**: the model can't go on. The answer says what stopped it. The run
  ends `failed`, after offering the browser to a person who is watching (§7).

If the answer is partial or a conclusion of its own, the model says what it saw
and what it could not find or do. The answer is trusted as it is: nothing reads
the page again or second-guesses it. It is capped at 4 KB. A `finish` without
an answer or an outcome fails the call, and the run goes on.

A sign-in, a captcha, a "not a robot" check or a verification code is for a
person. The model calls `ask_person` at once, with `login`, `captcha` or
`2fa`. A person is asked to take over (§7), and the run goes on from the page
they leave. A `captcha` is first given up to 15 seconds to clear by itself,
because some checks ("checking your browser…") move on after a few seconds.

`finish` can also ask for a screenshot of the page the run ended on. The model
asks for one when the request does, or when the answer is a chart, a map or a
layout that words lose. The run returns one JPEG of what the tab shows. When
the screenshot fails, the run is `done` all the same, without one. A `failed`
or `blocked` run returns none.

`browser.task.finished` carries `answer` (whether there was one),
`screen_reads` and `screenshot` (whether the run returned one). Neither the
answer, the page text nor a screenshot reaches a log, a trace or an event.

## 6. Who decides what

The rule of the whole design, and the reason it fits a small context:

| Owner | Decides | Given |
|---|---|---|
| Rules and the sidecar | facts: what is on the page, what changed, whether a box is expanded or invalid, whether the run is circling, whether a page is thin, which element a ref names now, whether a call is inside its schema and the allow-list | the DOM, the accessibility tree, the layout, the run's own history |
| Decision model (`decide`) | judgments among things offered: what a step commits, which suggestion a box should take, what is in the way of a run that stopped getting anywhere | a fenced state (the request, the page's address and title, the step and the element it acts on; for what is in the way, the page as the browser's model sees it) and closed criteria; never free text back |
| The browser's model (`plan`, else `chat`) | the tool calls, and the answer | the request, the fenced pages, its own earlier turns |
| `vision` | what a page with no text shows, and what the screen shows when `look` asks | a screenshot, with the request or the question `look` asked |
| The main agent (`chat`) | whether to browse, what to ask for, what to do with the answer | the tool's description and the compact result, tainted |

Without a `decide` role, the chat model judges each click's risk, one chat
call per click, and what is in the way of a run, with the same choices. The
browser's model picks suggestions itself.

Data crosses these lines in one direction and one shape. The page reaches a
model only inside a fence, capped, with its refs opaque. A model's answer
reaches the page only through the closed tool set, with a ref the sidecar
minted. Nothing a model says drives input by coordinates.

## 7. People

A person comes into a run in three ways: approving a risky step, taking over
the browser, and watching it.

### Risky steps

Before a step that commits something (a click, a type that submits, the
Enter or Space key), the decision model classifies it. It is shown the
element the step acts on, or the focused element for a key, and the dialogs
and alerts on the page. It answers `none`, `purchase`, `send` (posts,
messages, emails, forms to people), `delete` (deletes or cancels something)
or `account` (credentials or account settings). An answer it can't read fails
the call, and nothing is done.

Enter or Space with no ref goes to the focused element. When that element is
not among the ones the model was shown, the key is not pressed, and the model
is asked for a ref.

Anything but `none` is a step approval of the `browser.do` call
([security.md](security.md#step-approvals)), so every channel and app shows
it. The approval reads in fixed words: the class, the action, the key for a
key press, and the ref. It never shows an element's name or a typed value:

```
browser: a move classified purchase: click on g4r2
browser: a move classified purchase: key Space on g4r7
```

A step is answered `once` or deny, so every risky step asks again. A denied
or expired approval ends the run `blocked`. A detached run's or a guest's
step is denied at once, with nothing filed.

### Takeover

A takeover hands the browser to a person in the live view, to sign in, pass a
captcha or get the run past something it can't.

- **When a run asks.** A login, captcha or 2FA the model reports with
  `ask_person` always asks, and waits. A captcha asks only once it has not
  cleared by itself (§5). A `stuck` run asks only while somebody is watching the live
  view; nobody watching, the run ends `failed` at once. A run gets at most two
  takeovers. A detached run (a scheduled task) never asks: it ends `blocked`
  on a login, captcha or 2FA, and `failed` when it is stuck.
- **How long.** A takeover the run asked for times out after 5 minutes. A
  person who takes it has 15 minutes to hand it back, or the run takes it
  back. A login, captcha or 2FA that nobody took, or that was refused or not
  handed back, ends the run `blocked`; a stuck run likewise ends `failed`.
- **Taking over.** Only the people who started the run can take over, as
  with approvals ([security.md §5](security.md#5-approvals-and-grants)).
  While one of them does, the browser is locked to them: only their input
  reaches the page, and the run waits until they hand it back. Driving needs
  an app: when none of them has a paired device, nobody is asked and the run
  ends at once.
- **Chat channels** get the takeover request, a fixed sentence and a
  screenshot, in the conversation the run came from; in a room it names the
  requesters. A run nobody can take over gets the screenshot and why it
  stopped instead.
- **What a person types never enters a prompt, a message or a trace.** Input
  goes client → daemon → sidecar → CDP and is not logged anywhere. There is no
  credential vault: secrets are typed by their owner through a takeover and
  live on only as the site's own cookies in the agent's profile.

### The live view

A person watches an agent's browser from an app.

| Endpoint | Scope | What it does |
|---|---|---|
| `GET /v1/browser/sessions` | client | the agents' running browsers; a user's token sees the agents that user may use |
| `POST /v1/browser/sessions/{agent}/view` | client | a ticket for the stream: single-use, bound to the agent and the user, valid 60 seconds |
| `GET /v1/browser/sessions/{agent}/stream?ticket=` | the ticket | the API's one WebSocket |
| `POST /v1/browser/sessions/{agent}/takeover`, `…/release` | client | take the lock, and hand it back; `forbidden` unless the run is asking the caller, `conflict` when no takeover is pending, `not_found` when the agent has no browser running |
| `GET /v1/browser/viewer` | client | a minimal viewer page, for testing |

- **The stream.** A browser can't set an auth header on a WebSocket, so the
  ticket goes in the URL. Binary JPEG frames go out (quality 60 by default,
  30 to 80, up to 20 fps), and pointer, wheel, key, text, tab and quality
  events come in. A watcher that hasn't acknowledged its last frame skips
  frames, so a slow viewer never slows the browser.
- **The activity stream.** Watchers also see what the run does: the
  shortlists with names and values (secret fields empty), the alerts, and
  each action and its target. Never typed text or keys.
- **Who may watch.** A user of the agent; guests may not. Admin scope and the
  local socket see every agent.

## 8. The sidecar and Chromium

**The binary.** `browser.binary` when set, and then only that path. Otherwise
the first of `chromium`, `chromium-browser`, `chrome-for-testing`,
`google-chrome` and `google-chrome-stable` on `PATH`. Nothing is downloaded:
you install the browser and your distribution patches it. Chromium 136 or
newer is supported. An older one is reported, not refused: the sidecar still
launches it, while `holaclaw check` (`BRW001`), the sidecar's health answer
and the daemon's log at start say it is too old. With no browser at all the
sidecar still runs, and answers every call with an error.

**A window by default.** Chromium runs with a real 1280×1200 window on a
virtual display the sidecar starts for each agent (`Xvfb`, no TCP, its own
X authority file): a windowed browser is what sites expect, and native widgets
such as select popups exist. `headless = true` uses `--headless=new` on hosts
without X, and starts no display.

**Profiles follow agents**, like long-term memory: one Chromium and one
`--user-data-dir` per agent, under `<state>/profiles/<agent>/`. The state
directory is `holaclaw browser --state` when given, else the unit's
`StateDirectory`, else `<data_dir>/browser`. A browser starts on first use and
stops after 10 minutes idle. One that crashes comes back on the next call that
needs it. At most four run at once; a fifth agent's run fails with an error
rather than waiting. Agents never share cookies or logins, and every user of
an agent shares its logins, the same boundary as its workspace. Chromium
stores saved passwords with `--password-store=basic`: they are protected by
the profile's directory and the sidecar's own user, not a keyring.

**CDP rules:**

- CDP runs over `--remote-debugging-pipe`: no TCP port.
- `Runtime.enable`, `Console.enable` and main-world script are refused by the
  CDP layer itself. Pages are read through `DOM`, `DOMSnapshot` and
  `Accessibility`; anything else runs in an isolated world.
- Clicks and keys go through `Input.dispatch*`, so the page sees
  `isTrusted = true`. Text goes through `Input.insertText` in short chunks,
  after `DOM.focus`.
- Chromium starts without automation flags and with
  `--disable-blink-features=AutomationControlled`, so `navigator.webdriver` is
  false. It also gets `--use-angle=swiftshader` (software WebGL on Xvfb) and
  `--disable-features=Translate,MediaRouter`.
- No fingerprint spoofing, no proxy rotation, no captcha solving. HolaClaw
  browses as its owner, from its owner's machine.
- Pacing: a curved pointer path, a 60 ms dwell, 60 to 130 ms between chunks
  of text, ±25% jitter on every pause, and at most one action per agent per
  100 ms.
- Chromium's environment is reduced to an allow-list of variables.

The refused methods, trusted input and `navigator.webdriver` are each held by
a test against real Chromium.

**The allow-list.** `browser.allow` in an agent's `agent.toml` limits where
its browser may go; unset or empty means any site, with the policy gate, taint
and step approvals still in force. It is enforced in the sidecar, never in a
prompt: on every document request of every tab, popup and frame, before a
navigate, and on the URL a page settles on. A popup that was refused is
closed, and a page that left the list is walked back. A refused navigation
ends the run `blocked`.

**Pages and downloads.** A JavaScript dialog is dismissed before the next
action. Downloads are kept by the sidecar under an id, never the name the
site suggested: 50 MB per file and 200 MB per agent. A file is deleted once
the daemon has fetched it. One the daemon never fetched is deleted when the
agent's browser closes or the sidecar stops, or, once it is an hour old, the
next time the agent's browser opens: nothing sweeps them on a timer.

**The socket** is `0660`, reached by the daemon through the
`holaclaw-browser` group; file permissions are its only authentication. The
sidecar logs one line per request (method, path, status, time, and the agent
except on the stream), never a body.

## 9. Events and troubleshooting

- `browser.task.started`: `agent`, `detached`, `decider` (`decision` or
  `chat`), and `queued_ms` when the run waited for another run of the agent.
- `browser.task.finished`: `outcome` (`error` when the executor itself
  failed), `steps`, `rungs` (who carried the steps: index 2 the model, 6 a
  person), `move_budget`, `move_calls`, `generative_calls`, `decision_calls`,
  `waits`, `downloads`, `answer` (whether there was one), `screen_reads`,
  `screenshot` (whether the run returned one), `took_ms`, the URL and title it
  ended on, and the usage over every call it made, chat and decision alike:
  `prompt_tokens`, `completion_tokens`, `cost_nanousd` (the calls that
  reported a price) and `unpriced_calls` (those that didn't).
- `browser.move`: one per turn, numbered `n`: the tool calls it made
  (`calls`, each with its `tool`, its `target`, the ref and the element's
  name or the address, and `obstacle`, the answer when it asked what is in the
  way), `done`, `blocked` (the kind), `gave_up`, `not_run` (the calls past the
  limit, or after one that failed or changed the page), `checks` (how often
  the turn asked what is in the way), `took_ms`, and that turn's usage, with
  `cached_tokens` when the provider reports them.
- `browser.step`: one action, numbered `n`: `action`, `ref`, `role`,
  `target` (ref and name), `risk`, `rung`, `took_ms`, `opened`, `panel`, the
  pick (`picked`, `pick_ref`, `pick_target`), and the URL when it changed.
  Also waits (`action: wait`, `until`, `quiet`) and `held: queued`
  (`why: another_run`) for a run waiting for the browser.
- `browser.screenshot`: one per screenshot taken, whatever took it: `why`
  (`thin` for a page with no text read off the screen, `look` for one the
  `look` tool asked about, `return` for the one a run returns, `takeover` for
  the one a chat channel gets with a takeover request), `size` in bytes,
  `took_ms`, the page's `url` and `title` (absent
  on a takeover's), and `attached` (whether it was returned to the agent).
  Never the image, nor anything read off it.
- `browser.blocked`: `why`, one of `not_allowed`, `approval_refused`, `login`,
  `captcha`, `2fa` or `error` (a stuck run offered to a person). A login,
  captcha or 2FA is reported when it is met, even if a takeover then gets the
  run past it. A captcha that clears by itself is not reported.
- `browser.takeover.requested` (`agent`, `why`, `expires_at`, `requesters`),
  `browser.takeover.started` and `browser.takeover.ended` (`agent`,
  `user_id`; `reason`, `expired` or `cancelled`, when the run took it back).
- `browser.download`: `agent`, `name`, `size`.

The trace carries refs, fixed words, counts, the tools called, element names
and the URLs and titles a run passed through. Never page text beyond those,
typed values, the answer or pixels.

`holaclaw chat` shows a run as it happens: the task events and downloads at
`-v`, the turns and their calls, the steps and screenshots at `-vv`, a queued
run at every level. `holaclaw trace` lets you walk one afterwards, with each
step's duration and the token counts.

**Troubleshooting:**

- **Turns are slow.** Check the provider's routing key
  (`sort = "throughput"`) before adding a `plan` role: the route dominates
  latency, not the model.
- **The run fails at once, saying the model does not support tool calls.**
  The model that drives the browser needs `tools = true` (§2).
- **Consent banners and bot walls.** A login, captcha or "are you a robot"
  page asks for a takeover. A captcha is waited on first, in case it clears
  by itself. Nothing else is site-specific.
- **One run in detail.** `holaclaw trace <id>` has every turn and step, with
  their durations and token counts.
- **The browser doesn't start.** `holaclaw check` names the cause: no binary
  or one too old (`BRW001`), no Xvfb (`BRW002`), a sandbox the kernel won't
  allow (`BRW003`), or no sidecar on the socket (`BRW004`).

## 10. Searching and reading a page

Two tools use the browser without a run: they open one page, wait for it to
go quiet and read the document Chromium built. No model is asked anything, so
they cost a page load and nothing else.

**`web.search(query, limit?)`** loads the results page of a search engine and
returns what it lists, at most `limit` results (5 by default, 10 at most):

```
1. <title>
   <url>
   <snippet>
2. …
```

There is no search API and no key. `browser.search` picks the engine:
`duckduckgo` (the default, its lite page) or `bing`. Each result's link is the
address it leads to, not the engine's redirect; ads are left out. A query
with no results answers `no results for "<query>"`. A page that is not a
results page (a captcha, a consent wall, markup that changed) is an error
that names the engine, never an empty list. Nothing is followed: the agent
picks a result and fetches it. A query is at most 400 bytes and the result
at most 20000.

**`fetch(url, via: "browser")`** returns the page as Chromium renders it, after
its scripts have run. The default, `via: "curl"`, is a plain GET that never
touches the browser.

The other arguments work the same way for both:

- `format: "markdown"` keeps headings, links (made absolute), lists, tables and
  code blocks, where the default `text` flattens them. Elements the page
  hides are left out, as for `read` (§4). A page nested too deep to convert
  comes back as text. With `via: "curl"`,
  HolaClaw first asks the site for its own markdown version and returns that
  as it is when there is one.
- `max_bytes` caps the result.

The browser reads at most 5 MiB of a page's HTML. The result says so when a
page was longer.

Both go through the executor and the sidecar, so the rules of a run hold:

- **The allow-list** (§8) applies to the page they open. With `browser.allow`
  set, `web.search` needs the engine's host on it (`duckduckgo.com` or
  `bing.com`) and is refused, naming the host, when it is not.
- **One at a time.** They wait in the agent's queue behind a run or another
  read (§4), on a tab of their own, and wait for a person who has taken the
  browser over (§7).
- **Guests** are refused, as for `browser.do`. A guest keeps the plain
  `fetch`.
- **No browser, no fallback.** With the browser off, or turned off for the
  agent, both are an error the model can read. `via: "browser"` never quietly
  becomes a plain GET.
- **Tainted**, errors included, and `external` like `browser.do`
  ([security.md](security.md#4-tools-and-policies)).

A read emits no `browser.task.*` events: a wait in the queue is a
`browser.step` with `held: queued`, and a refused address a `browser.blocked`
with `why: not_allowed`.
