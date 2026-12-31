#### `task.cancel` is now `task.pause`, and tasks can be resumed and deleted

You can now pause a recurring task and resume it later. Ask the agent, or run `holaclaw tasks pause <id>` and `holaclaw tasks resume <id>` as an admin. To remove a task for good, or to stop one that runs only once, delete it: the agent has `task.delete`, and an admin has `holaclaw tasks delete <id>`.

The `task.cancel` tool is gone. If an agent's `tools` list or a `[policy.tools]` table names it, `holaclaw check` reports `CFG010` and the daemon does not start. Rename the entry to `task.pause`, and add `task.resume` and `task.delete` if the agent should have them.

Tasks that you cancelled before the upgrade stay `cancelled` and cannot be resumed.
