package daemon

import (
	"context"
	"slices"

	"holaclaw/internal/config"
	"holaclaw/internal/event"
)

// editConfig is api.Backend.EditConfig: one edit of the config directory,
// validated against this daemon's tool registry, and a config.changed event
// for one that wrote a file. The event names the file and the keys; a value
// is never recorded. The running daemon keeps the config it started on.
func (d *Daemon) editConfig(ctx context.Context, e config.Edit, by event.ID) (bool, error) {
	changed, err := config.Apply(d.App.Config.Dir, e, d.App.Registry.Names())
	if err != nil || !changed {
		return false, err
	}
	set := make([]string, 0, len(e.Set))
	for k := range e.Set {
		set = append(set, k)
	}
	slices.Sort(set)
	d.log.Warn("config changed over the API; it applies after a restart", "file", e.File, "by", string(by))
	d.App.Events.Emit(context.WithoutCancel(ctx), event.New(event.ConfigChanged, "", "", "", map[string]any{
		"file": e.File, "set": set, "unset": append([]string{}, e.Unset...), "by": by,
	}))
	return true, nil
}
