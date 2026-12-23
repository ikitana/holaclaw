package daemon

import (
	"context"
	"errors"
	"sort"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/scratch"
	"holaclaw/internal/store"
)

// scratchBackend serves the scratch folders to the API.
type scratchBackend struct{ d *Daemon }

// ListScratch is every scratch folder, by agent and the largest first.
func (b scratchBackend) ListScratch(_ context.Context) ([]gen.ScratchFolder, error) {
	folders, err := scratch.List(b.d.App.DataDir)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(folders, func(i, j int) bool {
		if folders[i].Agent != folders[j].Agent {
			return folders[i].Agent < folders[j].Agent
		}
		return folders[i].Size > folders[j].Size
	})
	out := make([]gen.ScratchFolder, 0, len(folders))
	for _, f := range folders {
		out = append(out, gen.ScratchFolder{Agent: f.Agent, Id: f.Session, Size: f.Size, ModifiedAt: f.Modified})
	}
	return out, nil
}

// ClearScratch deletes one scratch folder. The turn of the conversation it
// belongs to is stopped first, as removeScratch does: a command would lose
// its files as it runs, and the turn's next tool call would make the folder
// again. A folder that is no session's, or another agent's, stops nothing.
func (b scratchBackend) ClearScratch(ctx context.Context, agent, id string) error {
	if sess, err := b.d.App.Store.GetSession(ctx, event.ID(id)); err == nil && sess.Agent == agent {
		if err := b.d.stopTurn(ctx, sess.ID); err != nil {
			return err
		}
	}
	return scratch.RemoveFolder(b.d.App.DataDir, agent, id)
}

// stopTurn cancels the running turn of a session and waits for it to end.
func (d *Daemon) stopTurn(ctx context.Context, id event.ID) error {
	if d.Sessions == nil {
		return nil
	}
	return d.Sessions.Stop(ctx, id)
}

// removeScratch deletes the scratch folder of a session. Its running turn is
// stopped first, and waited for: a tool call of a turn that outlived the
// folder would make it again, and nothing would remove it after that.
func (d *Daemon) removeScratch(ctx context.Context, sess store.Session) error {
	if err := d.stopTurn(ctx, sess.ID); err != nil {
		return err
	}
	return scratch.Remove(d.App.DataDir, sess.Agent, string(sess.ID))
}

// removeUserScratch deletes the scratch folders of a deleted identity's
// sessions: a person's conversations, or a room's and its threads'. The
// sessions stay, with no identity.
func (d *Daemon) removeUserScratch(ctx context.Context, id event.ID) error {
	sessions, err := d.App.Store.ListSessions(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range sessions {
		if s.UserID == id {
			errs = append(errs, d.removeScratch(ctx, s))
		}
	}
	return errors.Join(errs...)
}
