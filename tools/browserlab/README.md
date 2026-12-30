# browserlab: a workbench for the browser loop

A dev tool (never shipped). It runs the **real** loop behind `browser.do`
(`internal/browser`) over a real Chromium, with no daemon and no agent in
front, so the loop can be watched, stepped through and measured on its own.
A person works in the page, and everything a run did is also on disk as plain
files, for whoever would rather read those.

`browserstream` watches the browser of a live agent. `eval browser` scores the
loop against fixed tasks. The lab is for finding out *why* a run went the way
it did.

## Start it

    # the models of an agent you already have
    nix develop -c just browserlab --config ~/.config/holaclaw --agent main

    # models of testdata/eval/models.toml, with OPENROUTER_KEY set
    nix develop -c just browserlab --plan deepseek-v4-flash-free

Then open http://127.0.0.1:8092.

There are two models. `plan` drives the browser. `decide` is optional and
answers the narrow questions, such as what a click would commit. Without it
the plan model answers them. With `--config`, `--plan` and `--decide` name
models of that config and win over the agent's roles, and `--decide none` turns
the agent's off. An agent with no `plan` role drives with its `chat` model, as
it does live. Without `--config`, `--decide` also needs `--decide-url`, and
paid models need `--paid`.

Only the config and its secrets are read. The agent's database is never
opened. A model on a Codex subscription is refused: its login works for one
process at a time, and using it here could log the live agent out.

The lab runs the code it was built from, so restart it after a change.

Runs are kept until you delete them. `--clean` deletes them all, with their
comments and verdicts, and then starts the lab. Your cases stay.

## From a chat message

With `--config` you can also start one step earlier. Press **New run**, write
what you would tell the agent and press **Ask the agent**. Its chat model gets the message with the
agent's own prompt, skills and tools, and the lab takes its first decision. When
that is a `browser.do` call, its request and address fill the form. Nothing
runs until you say so. When it is something else, such as `web.search`, you see
that instead.

The agent sees the message as the first of a new chat, without memories or the
tools of its connectors, which are all in the database. No tool is run and
nothing is written to the agent. `--chat` picks another model of the config.

The run keeps the message and what the agent called, under "How it was asked".
A case saved from it keeps the message too, and says whether the request is
the agent's or was edited.

## A run

**Run** goes to the end, and **Pause** stops it at the next stop. **Step by
step** stops twice in every turn:

1. Before the model is asked, to judge what it is about to see.
2. Before its calls are run, to judge what it decided.

At a stop you can go on, ask the model the same thing again to see whether its
choice is stable, or answer in its place. A run where somebody chose the
answer is marked *assisted*. The time spent at a stop does not
count towards the run's limits, which are production's.

Each turn shows the whole request, the answer, what the browser did and what
came back. It also links all the text of the page, to tell "it was not on the
page" from "it was not shown to the model". What came back is read off the
next request, so the last turn of a run has none.

Every run gets a new browser profile. Risky steps are always refused and
nobody can take the browser over, so a run never buys or sends anything.

## Cases

A case is a request with its right answer. With `match` patterns its runs are
judged by themselves. Without, you mark each one right or wrong. A wrong run
can also name the first turn that went wrong, and why.

Every run names the version of the code it was made with: the commit, plus a
hash of the uncommitted changes to `internal/`, which are kept in `versions/`.

No private data: a case is something a stranger could look up, with no login
and nothing from a real conversation (AGENTS.md, "Models and data").

## The files

They are in `~/.local/state/holaclaw-browserlab`, or in `--dir`. Runs hold whole
pages, so keep them out of the repository.

    cases/<name>.toml           edit them here or in the page
    runs/<id>/run.json          the outcome, the numbers and the verdict
    runs/<id>/turn-NN.json      the request, the answers, what the browser did
    runs/<id>/turn-NN.jpg       the page the turn was decided on
    runs/<id>/turn-NN.page.md   all of that page's text
    runs/<id>/events.jsonl      the loop's trace events
    runs/<id>/comments.jsonl

## Reading a run

The left column of a run is the run from top to bottom: the result, the first
page, and every turn with its share of the time. A turn that deserves a look
says why, such as "Nothing found" or "Dialog open". While the run is going,
**Live view** is at the top.

Open a turn to see what the model called, what it saw and what happened. The
model names an element by a ref, such as `g1r11`, and the lab puts the
element's own name next to it. The safety check asks what a move would commit.
It never chooses the next move.

The lab takes the text apart to show it this way. **Exact call and reply** and
**Sent to the model** have it word for word, which is what to look at when the
wording itself may be the problem.

## From a terminal

These act on the lab that is open, so whoever is on the page sees them:

    go run ./tools/browserlab run terrestrial --step
    go run ./tools/browserlab run --all --times 3

The page's own API answers `curl` as well. A POST takes JSON:

    GET  /api/state             the run in flight and the stop it is at
    GET  /api/runs/{id}         a run with its turns and comments
    POST /api/ask               {"message": "…"}: what the agent would do with it
    POST /api/command           {"stop": 3, "do": "step"}
                                do: step, run, again, use (with "use": 1),
                                calls (with "calls": [{"name": …, "args": {…}}])
    POST /api/runs/{id}/comments   {"turn": 2, "author": "claude", "text": "…"}

The lab has no login. It refuses requests from other sites' pages, but anyone
who can reach its address can use it, so keep it on 127.0.0.1.

## How it looks

The page follows the HolaClaw design system, dark or light as your system is.
Two files in `assets/` are unchanged copies from the design project:
`tokens.css` and `browser-lab.css`, the styles of its "Browser Lab" page
(`styles/Browser-Lab.css`). Copy them again when the design changes. What the
design does not draw, such as answering in the model's place, is styled in
`page.html`. The fonts are in `assets/` too, with their licences, so the page
loads nothing from outside.
