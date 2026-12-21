package daemon

import (
	"context"
	"io"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
	"holaclaw/internal/tool/tools"
)

// attachments serves the attachment tools from the store. What a call may
// see is the attachments of its partition: the sessions of its agent whose
// Partition is the call's, both trusted fields of the Call.
type attachments struct{ d *Daemon }

func (b attachments) ListAttachments(ctx context.Context, c tool.Call) ([]tools.AttachmentInfo, error) {
	st := b.d.App.Store
	sessions, err := b.sessions(ctx, c.Agent, c.Partition)
	if err != nil || len(sessions) == 0 {
		return nil, err
	}
	ids := make([]event.ID, 0, len(sessions))
	for id := range sessions {
		ids = append(ids, id)
	}
	msgs, err := st.ListAttachmentMessages(ctx, ids)
	if err != nil {
		return nil, err
	}
	owners := map[event.ID]bool{}
	var out []tools.AttachmentInfo
	for _, m := range msgs {
		tainted := m.Tainted
		if m.Role == event.RoleUser {
			// From a person: outside content unless the owner sent it. A
			// message with no sender is its session's user's.
			sender := m.UserID
			if sender == "" {
				sender = sessions[m.SessionID].UserID
			}
			owner, known := owners[sender]
			if !known {
				i, err := st.GetIdentity(ctx, sender)
				owner = err == nil && i.Role == store.RoleOwner && !i.Disabled()
				owners[sender] = owner
			}
			tainted = !owner
		}
		for _, a := range m.Attachments {
			if a.BlobID != "" {
				out = append(out, tools.AttachmentInfo{Attachment: a, At: m.CreatedAt, Tainted: tainted})
			}
		}
	}
	return out, nil
}

// sessions is the sessions of one partition of an agent, by id.
func (b attachments) sessions(ctx context.Context, agent, partition string) (map[event.ID]store.Session, error) {
	all, err := b.d.App.Store.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := map[event.ID]store.Session{}
	for _, s := range all {
		if s.Agent == agent && Partition(s) == partition {
			out[s.ID] = s
		}
	}
	return out, nil
}

func (b attachments) OpenAttachment(ctx context.Context, at tools.AttachmentInfo) (io.ReadCloser, error) {
	rc, _, err := b.d.App.Store.OpenBlob(ctx, at.BlobID)
	return rc, err
}
