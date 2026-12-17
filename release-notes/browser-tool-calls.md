#### A `plan` model now needs `tools = true`

The browser now drives pages with tool calls. If an agent sets a `plan` model, that model must support them.

A `plan` model without `tools = true` is a config error, and `holaclaw check` reports it. The browser no longer falls back to the `chat` model.

To fix it, set `tools = true` on the model. You can also remove the `plan` role, and the `chat` model will drive the browser instead.
