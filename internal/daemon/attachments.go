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
// see is the attachments of its own session, a trusted field of the Call.
type attachments struct{ d *Daemon }

func (b attachments) ListAttachments(ctx context.Context, c tool.Call) ([]tools.AttachmentInfo, error) {
	st := b.d.App.Store
	msgs, err := st.ListAttachmentMessages(ctx, c.SessionID)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	sess, err := st.GetSession(ctx, c.SessionID)
	if err != nil {
		return nil, err
	}
	owners := map[event.ID]bool{}
	var out []tools.AttachmentInfo
	for _, m := range msgs {
		// An image a tool showed the model is no file the conversation was
		// sent: files.read on its path shows it again.
		if m.Role == event.RoleTool {
			continue
		}
		tainted := m.Tainted
		if m.Role == event.RoleUser {
			// From a person: outside content unless the owner sent it. A
			// message with no sender is its session's user's.
			sender := m.UserID
			if sender == "" {
				sender = sess.UserID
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

func (b attachments) OpenAttachment(ctx context.Context, at tools.AttachmentInfo) (io.ReadCloser, error) {
	rc, _, err := b.d.App.Store.OpenBlob(ctx, at.BlobID)
	return rc, err
}
