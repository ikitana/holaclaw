package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

// Attachments reads what the conversation was sent. The daemon implements it:
// which attachments a call may see comes from the Call's session, never from
// the model, so an id from another conversation finds nothing.
type Attachments interface {
	// ListAttachments is every attachment of the messages of the call's
	// session, newest first.
	ListAttachments(ctx context.Context, c tool.Call) ([]AttachmentInfo, error)
	// OpenAttachment is the stored bytes of one of them; the caller closes it.
	OpenAttachment(ctx context.Context, a AttachmentInfo) (io.ReadCloser, error)
}

// AttachmentInfo is an attachment and what its message says about it.
type AttachmentInfo struct {
	event.Attachment
	// At is when its message was stored.
	At time.Time
	// Tainted marks an attachment that came from someone other than the owner.
	Tainted bool
}

const (
	// attachmentsDir is where attachment.open keeps its copies, in the
	// scratch folder: attachments/<attachment id>/<name>.
	attachmentsDir = "attachments"

	attachmentListDefault = 20
	attachmentListMax     = 100
)

// cloneFile is reflink; a test swaps it to take either way of copying.
var cloneFile = reflink

// RegisterAttachment adds attachment.list and attachment.open.
func RegisterAttachment(r *tool.Registry, s Attachments) error {
	if s == nil {
		return errors.New("tools: RegisterAttachment needs an attachment backend")
	}
	for _, t := range []tool.Tool{&attachmentList{atts: s}, &attachmentOpen{atts: s}} {
		if err := r.Register(t); err != nil {
			return err
		}
	}
	return nil
}

// copyPath is where the copy of an attachment lives, inside the scratch Root.
// The id is checked here and the name reduced to a plain file name: neither
// can name anything outside attachments/<id>/.
func copyPath(a event.Attachment) (string, bool) {
	if !a.ID.Valid() {
		return "", false
	}
	return path.Join(attachmentsDir, string(a.ID), safeName(a.Name)), true
}

type attachmentList struct{ atts Attachments }

func (*attachmentList) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "attachment.list",
		Description: "List the files that people sent in this conversation. " +
			"The newest file is first. " +
			"Each line shows the id, name, kind, type, size in bytes and date of one file. " +
			"If attachment.open made a copy of the file, the line ends with the path of the copy. " +
			"limit is the maximum number of files to list. " +
			"The default is 20 and the maximum is 100.",
		Parameters: object{Properties: map[string]prop{"limit": {Type: tInteger}}}.raw(),
	}
}

func (*attachmentList) Risk() tool.Risk { return tool.RiskRead }

func (t *attachmentList) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		Limit int `json:"limit"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("attachment.list: bad arguments: %v", err), nil
	}
	limit := a.Limit
	if limit <= 0 {
		limit = attachmentListDefault
	}
	if limit > attachmentListMax {
		limit = attachmentListMax
	}
	all, err := t.atts.ListAttachments(ctx, c)
	if err != nil {
		return errf("attachment.list: %v", err), nil
	}
	if len(all) == 0 {
		return tool.Result{Text: "(no attachments in this conversation)\n"}, nil
	}
	shown := all
	if len(shown) > limit {
		shown = shown[:limit]
	}
	// A copy can only be where the scratch folder already is: listing does
	// not create it.
	var root *os.Root
	if filepath.IsAbs(c.Scratch) {
		if root, err = os.OpenRoot(c.Scratch); err == nil {
			defer root.Close() //nolint:errcheck // read-only
		}
	}
	var b strings.Builder
	tainted := false
	for _, at := range shown {
		tainted = tainted || at.Tainted
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%s", at.ID, safeName(at.Name), at.Kind, at.MIME, at.Size,
			at.At.UTC().Format("2006-01-02 15:04Z"))
		if rel, ok := copyPath(at.Attachment); ok && root != nil {
			if st, err := root.Lstat(rel); err == nil && st.Mode().IsRegular() {
				fmt.Fprintf(&b, "\t%s", filepath.Join(c.Scratch, rel))
			}
		}
		b.WriteByte('\n')
	}
	if more := len(all) - len(shown); more > 0 {
		fmt.Fprintf(&b, "[%d older attachments not listed]\n", more)
	}
	return tool.Result{Text: capText(b.String(), maxReadBytes), Tainted: tainted}, nil
}

type attachmentOpen struct{ atts Attachments }

func (*attachmentOpen) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "attachment.open",
		Description: "Copy one file from this conversation into your scratch folder. " +
			"The result is the absolute path of the copy. " +
			"Use the copy to read, convert or attach the file. " +
			"id is the id in the [attachment: …] line of the file, or the id that attachment.list shows. " +
			"If a copy is already there, the tool keeps that copy and your changes to it.",
		Parameters: object{
			Properties: map[string]prop{"id": {Type: tString}},
			Required:   []string{"id"},
		}.raw(),
	}
}

func (*attachmentOpen) Risk() tool.Risk { return tool.RiskRead }

func (t *attachmentOpen) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("attachment.open: bad arguments: %v", err), nil
	}
	id := event.ID(strings.TrimSpace(a.ID))
	// Only an attachment id names a file here. A blob id is a content hash,
	// the same for everyone who was ever sent those bytes.
	if !id.Valid() {
		return errf("attachment.open: %q is not an attachment id; attachment.list shows them", a.ID), nil
	}
	all, err := t.atts.ListAttachments(ctx, c)
	if err != nil {
		return errf("attachment.open: %v", err), nil
	}
	var at *AttachmentInfo
	for i := range all {
		if all[i].ID == id {
			at = &all[i]
			break
		}
	}
	if at == nil {
		return errf("attachment.open: no attachment %s in this conversation; attachment.list shows them", id), nil
	}
	rel, _ := copyPath(at.Attachment) // the id was checked above
	root, err := openScratch(c)
	if err != nil {
		return errf("%v", err), nil
	}
	defer root.Close() //nolint:errcheck // every write is closed on its own
	abs := filepath.Join(c.Scratch, rel)
	res := tool.Result{Tainted: at.Tainted}

	if st, err := root.Lstat(rel); err == nil {
		if !st.Mode().IsRegular() {
			return errf("attachment.open: %s is not a file; delete it with files.rm and open the attachment again", abs), nil
		}
		state := "unchanged since it was copied"
		if changed, err := modified(root, rel, st, at.Attachment); err != nil {
			return errf("attachment.open: %s: %v", abs, err), nil
		} else if changed {
			state = "modified since it was copied; it was not replaced"
		}
		res.Text = fmt.Sprintf("%s\nalready in your scratch folder, %s", abs, state)
		return res, nil
	}

	src, err := t.atts.OpenAttachment(ctx, *at)
	if err != nil {
		return errf("attachment.open: %s: %v", id, err), nil
	}
	defer src.Close() //nolint:errcheck // read-only
	if err := root.MkdirAll(path.Dir(rel), 0o700); err != nil {
		return jailErr("attachment.open", abs, err), nil
	}
	// Written under another name and renamed: half a file, left by a copy
	// that failed or a daemon that was killed, would read as a modified copy.
	tmp := path.Join(path.Dir(rel), ".copy-"+string(event.NewID()))
	dst, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return jailErr("attachment.open", abs, err), nil
	}
	defer root.Remove(tmp) //nolint:errcheck // no-op once renamed
	n, err := copyBlob(dst, src)
	if err == nil {
		err = dst.Sync()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, rel)
	}
	if err != nil {
		return errf("attachment.open: copying %s failed: %v", id, err), nil
	}
	res.Text = fmt.Sprintf("%s\ncopied %s (%s, %d bytes) to your scratch folder", abs, safeName(at.Name), at.MIME, n)
	return res, nil
}

// copyBlob fills dst with src and returns its size. It shares the blob's
// blocks where the filesystem can (a reflink: no bytes copied, and a write to
// either file leaves the other alone), and copies the bytes otherwise. It is
// never a hard link: an edit of the copy would then change the stored blob.
func copyBlob(dst *os.File, src io.Reader) (int64, error) {
	if f, ok := src.(*os.File); ok && cloneFile(dst, f) == nil {
		st, err := dst.Stat()
		if err != nil {
			return 0, err
		}
		return st.Size(), nil
	}
	return io.Copy(dst, src)
}

// modified reports whether a copy no longer holds the attachment's bytes: the
// blob id is their sha256.
func modified(root *os.Root, rel string, st os.FileInfo, a event.Attachment) (bool, error) {
	if st.Size() != a.Size {
		return true, nil
	}
	f, err := root.Open(rel)
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) != a.BlobID, nil
}
