#### The model that drives the browser now needs `tools = true`

The browser now drives pages with tool calls. The model that drives it is the `plan` model, or the `chat` model when there is no `plan` role. That model must support tool calls.

A `plan` model without `tools = true` is a config error, and `holaclaw check` reports it. The browser no longer falls back to the `chat` model. Without a `plan` role, an agent that lists `browser.do` and has a `chat` model without `tools = true` is a config error too.

To fix it, set `tools = true` on the model that drives the browser. You can also remove the `plan` role, if your `chat` model has `tools = true`.
