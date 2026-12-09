# Changelog

What changed in each HolaClaw release. `just changelog` writes each section
from the release notes merged with the changes (`release-notes/`) and the
commit subjects on `main`, and the release workflow publishes it as the notes
of the release.

## v1.2.0 (2026-12-04)

### Breaking changes

- **tasks:** make the tasks API read-only and add task.list and task.cancel ([#60](https://github.com/ikitana/holaclaw/pull/60))

### Features

- **task:** relay task results through the chat's model ([#54](https://github.com/ikitana/holaclaw/pull/54))
- **policy:** add a guard policy value and deprecate guard_mode ([#57](https://github.com/ikitana/holaclaw/pull/57))
- **api:** filter the session list by kind ([#58](https://github.com/ikitana/holaclaw/pull/58))
- **approval:** let requesters answer their own approvals, grants per person ([#61](https://github.com/ikitana/holaclaw/pull/61))
- **api:** let admins change the config over the API and the CLI ([#59](https://github.com/ikitana/holaclaw/pull/59))
- **api:** add a last message preview to sessions ([#65](https://github.com/ikitana/holaclaw/pull/65))
- **api:** report a run id on /status, new on every start and restart ([#67](https://github.com/ikitana/holaclaw/pull/67))
- **policy:** deny guests every tool class by default ([#64](https://github.com/ikitana/holaclaw/pull/64))
- **approval:** let requesters answer prompts and take over the browser ([#63](https://github.com/ikitana/holaclaw/pull/63))
- **approval:** let tools raise step approvals tied to their call ([#68](https://github.com/ikitana/holaclaw/pull/68))

### Fixes

- **cli:** accept a shell-escaped address in connectors code ([#43](https://github.com/ikitana/holaclaw/pull/43))
- **connector:** say why a code finds no open authorization ([#44](https://github.com/ikitana/holaclaw/pull/44))
- **cli:** show an approval's arguments in attached chat ([#53](https://github.com/ikitana/holaclaw/pull/53))

**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.1.0...v1.2.0>

## v1.1.0 (2026-11-24)

### Features

- **cli:** add tasks list command ([#25](https://github.com/ikitana/holaclaw/pull/25))
- **check:** report a model id the provider does not serve ([#29](https://github.com/ikitana/holaclaw/pull/29))
- **cli:** add restart command to restart the daemon ([#30](https://github.com/ikitana/holaclaw/pull/30))
- **browser:** return a screenshot of the page a run ends on ([#38](https://github.com/ikitana/holaclaw/pull/38))

### Fixes

- **codex:** use tokens stored with PUT credentials without a restart ([#36](https://github.com/ikitana/holaclaw/pull/36))
- **cli:** say that login codex needs device code sign-in enabled ([#32](https://github.com/ikitana/holaclaw/pull/32))
- **browser:** give Chromium the same basic fonts in every deployment ([#41](https://github.com/ikitana/holaclaw/pull/41))

### Documentation

- **guides:** add a guide to set up and use decision models ([#37](https://github.com/ikitana/holaclaw/pull/37))
- **browser:** tighten how a run decides to return a screenshot

**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.0.0...v1.1.0>

## v1.0.0 (2026-11-16)

### Features

- Initial commit
