package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// fakeAttachments is an Attachments over bodies kept in files, as the blob
// store keeps them, so a copy can take the reflink path.
type fakeAttachments struct {
	dir     string
	list    []AttachmentInfo
	listErr error
	// open, when set, replaces the stored body.
	open func() (io.ReadCloser, error)
}

func (f *fakeAttachments) ListAttachments(context.Context, tool.Call) ([]AttachmentInfo, error) {
	return f.list, f.listErr
}

func (f *fakeAttachments) OpenAttachment(_ context.Context, a AttachmentInfo) (io.ReadCloser, error) {
	if f.open != nil {
		return f.open()
	}
	return os.Open(filepath.Join(f.dir, a.BlobID))
}

// add stores a body and returns its attachment, newest first in the list.
func (f *fakeAttachments) add(t *testing.T, name, body string) AttachmentInfo {
	t.Helper()
	sum := sha256.Sum256([]byte(body))
	blob := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(f.dir, blob), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	a := AttachmentInfo{
		Attachment: event.Attachment{ID: event.NewID(), BlobID: blob, SHA256: blob, MIME: "text/plain",
			Name: name, Size: int64(len(body)), Kind: event.KindDocument},
		At: time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC),
	}
	f.list = append([]AttachmentInfo{a}, f.list...)
	return a
}

func attachmentRig(t *testing.T) (*tool.Registry, *fakeAttachments, string) {
	t.Helper()
	f := &fakeAttachments{dir: t.TempDir()}
	r := tool.NewRegistry()
	if err := RegisterAttachment(r, f); err != nil {
		t.Fatal(err)
	}
	return r, f, filepath.Join(t.TempDir(), "scratch", "main", "aaaa")
}

func TestRegisterAttachment(t *testing.T) {
	if err := RegisterAttachment(tool.NewRegistry(), nil); err == nil {
		t.Fatal("RegisterAttachment took a nil backend")
	}
	r, _, _ := attachmentRig(t)
	for _, n := range []string{"attachment.list", "attachment.open"} {
		tl, ok := r.Get(n)
		if !ok {
			t.Fatalf("%s is not registered", n)
		}
		if tl.Risk() != tool.RiskRead {
			t.Errorf("%s: risk %s, want read", n, tl.Risk())
		}
		t.Logf("%-16s %3d tokens", n, tool.SchemaTokens(tl.Spec()))
	}
}

func TestAttachmentOpenCopiesIntoScratch(t *testing.T) {
	r, f, scratch := attachmentRig(t)
	a := f.add(t, "report.txt", "quarterly numbers\n")
	want := filepath.Join(scratch, "attachments", string(a.ID), "report.txt")

	res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)})
	if res.IsError || res.Tainted || !strings.HasPrefix(res.Text, want+"\n") || !strings.Contains(res.Text, "copied report.txt (text/plain, 18 bytes)") {
		t.Fatalf("open = %q (err=%v tainted=%v), want the path %s", res.Text, res.IsError, res.Tainted, want)
	}
	if got, err := os.ReadFile(want); err != nil || string(got) != "quarterly numbers\n" {
		t.Fatalf("copy = %q, %v", got, err)
	}
	if st, err := os.Stat(want); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("copy mode = %v, %v; want 0600", st.Mode().Perm(), err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(want)); len(ents) != 1 {
		t.Errorf("the copy's folder holds %d files, want only the copy", len(ents))
	}
	// The copy is a file the other tools reach by the path they were given.
	// What it holds was sent by someone: reading it is reading outside
	// content, by either way of naming it.
	reg := registry(t, Deps{Blobs: &fakeBlobs{}})
	ws := t.TempDir()
	for _, p := range []string{want, filepath.Join("attachments", string(a.ID), "report.txt")} {
		got := runIn(t, reg, "files.read", ws, scratch, map[string]any{"path": p})
		if got.IsError || got.Text != "quarterly numbers\n" || !got.Tainted {
			t.Fatalf("files.read of %s = %q (err=%v tainted=%v), want the body, untrusted", p, got.Text, got.IsError, got.Tainted)
		}
	}
	// Only a copy is marked: the agent's own files are not, in the scratch
	// folder or under the same name in the workspace.
	for _, dir := range []string{scratch, ws} {
		own := filepath.Join(dir, "attachments-notes", "n.txt")
		same := filepath.Join(ws, "attachments", "n.txt")
		for _, p := range []string{own, same} {
			runIn(t, reg, "files.write", ws, scratch, map[string]any{"path": p, "content": "mine"})
			if got := runIn(t, reg, "files.read", ws, scratch, map[string]any{"path": p}); got.IsError || got.Tainted {
				t.Errorf("files.read of %s = err %v, tainted %v; want the agent's own file", p, got.IsError, got.Tainted)
			}
		}
	}

	// A second open returns the same path and leaves the file alone.
	res = runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)})
	if res.IsError || !strings.HasPrefix(res.Text, want+"\n") || !strings.Contains(res.Text, "unchanged since it was copied") {
		t.Fatalf("second open = %q (err=%v)", res.Text, res.IsError)
	}

	// The agent's edits survive, and the open says the copy is no longer the
	// attachment: by content, at the same size too.
	for _, edit := range []string{"quarterly numbers, edited\n", "QUARTERLY numbers\n"} {
		if err := os.WriteFile(want, []byte(edit), 0o600); err != nil {
			t.Fatal(err)
		}
		res = runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)})
		if res.IsError || !strings.HasPrefix(res.Text, want+"\n") || !strings.Contains(res.Text, "modified since it was copied") {
			t.Fatalf("open after an edit = %q (err=%v)", res.Text, res.IsError)
		}
		if got, _ := os.ReadFile(want); string(got) != edit {
			t.Fatalf("open replaced an edited copy: %q", got)
		}
	}
	// The stored body was never the copy's: it is still what was sent.
	if got, _ := os.ReadFile(filepath.Join(f.dir, a.BlobID)); string(got) != "quarterly numbers\n" {
		t.Fatalf("the stored blob changed: %q", got)
	}
}

func TestAttachmentOpenRefusals(t *testing.T) {
	r, f, scratch := attachmentRig(t)
	a := f.add(t, "a.txt", "aaa")
	for name, id := range map[string]string{
		"a blob id, though it names a stored blob": a.BlobID,
		"an id of no attachment here":              string(event.NewID()),
		"a path":                                   "../" + string(a.ID),
		"nothing":                                  "",
		"a name":                                   "a.txt",
	} {
		res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": id})
		if !res.IsError {
			t.Errorf("%s: open succeeded: %q", name, res.Text)
		}
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused open created the scratch folder: %v", err)
	}

	// No scratch folder, a backend that fails, a body that cannot be opened
	// or breaks half way: an error the model reads, and no file left behind.
	if res := runIn(t, r, "attachment.open", "", "", map[string]any{"id": string(a.ID)}); !res.IsError || !strings.Contains(res.Text, "scratch") {
		t.Errorf("open without a scratch folder = %q (err=%v)", res.Text, res.IsError)
	}
	f.open = func() (io.ReadCloser, error) { return nil, errors.New("blob is gone") }
	if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)}); !res.IsError || !strings.Contains(res.Text, "blob is gone") {
		t.Errorf("open of a missing blob = %q (err=%v)", res.Text, res.IsError)
	}
	f.open = func() (io.ReadCloser, error) {
		return io.NopCloser(iotest.TimeoutReader(strings.NewReader("half of it"))), nil
	}
	if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)}); !res.IsError {
		t.Errorf("open with a broken body succeeded: %q", res.Text)
	}
	dir := filepath.Join(scratch, "attachments", string(a.ID))
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Errorf("a failed copy left %d files, %v", len(ents), err)
	}
	f.open = nil
	// A daemon killed half way leaves its unfinished file under another
	// name: the next open copies the attachment, it does not find a copy.
	if err := os.WriteFile(filepath.Join(dir, ".copy-killed"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)}); res.IsError || !strings.Contains(res.Text, "copied a.txt") {
		t.Errorf("open after a killed copy = %q (err=%v), want a fresh copy", res.Text, res.IsError)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(got) != "aaa" {
		t.Errorf("copy after a killed one = %q, want the whole body", got)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	f.listErr = errors.New("the store is closed")
	for _, n := range []string{"attachment.open", "attachment.list"} {
		if res := runIn(t, r, n, "", scratch, map[string]any{"id": string(a.ID)}); !res.IsError || !strings.Contains(res.Text, "the store is closed") {
			t.Errorf("%s with a failing backend = %q (err=%v)", n, res.Text, res.IsError)
		}
	}
	f.listErr = nil

	// Something that is not a file where the copy goes is not followed.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("classified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)}); !res.IsError || !strings.Contains(res.Text, "not a file") {
		t.Errorf("open over a symlink = %q (err=%v)", res.Text, res.IsError)
	}
	if got, _ := os.ReadFile(outside); string(got) != "classified" {
		t.Fatalf("the file outside scratch was touched: %q", got)
	}
}

// A file name is the sender's: whatever it holds, the copy is a plain file
// in attachments/<id>/ and nothing is written anywhere else.
func TestAttachmentOpenHostileNames(t *testing.T) {
	for _, name := range []string{
		"../../../../etc/cron.d/job", "/etc/passwd", "..", ".", "", "a/../../b.txt",
		`..\..\win.ini`, ".hidden", "new\nline\x00.txt", strings.Repeat("long", 200) + ".txt",
	} {
		r, f, scratch := attachmentRig(t)
		a := f.add(t, name, "body")
		res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)})
		if res.IsError {
			t.Errorf("%q: open failed: %s", name, res.Text)
			continue
		}
		dir := filepath.Join(scratch, "attachments", string(a.ID))
		ents, err := os.ReadDir(dir)
		if err != nil || len(ents) != 1 || !ents[0].Type().IsRegular() {
			t.Errorf("%q: %s holds %v, %v; want one file", name, dir, ents, err)
			continue
		}
		got := filepath.Join(dir, ents[0].Name())
		if !strings.HasPrefix(res.Text, got+"\n") || len(ents[0].Name()) > 120 {
			t.Errorf("%q: copied to %q, answered %q", name, got, res.Text)
		}
		// Nothing else anywhere under the scratch root's parent.
		var files []string
		_ = filepath.WalkDir(filepath.Dir(filepath.Dir(scratch)), func(p string, d os.DirEntry, _ error) error {
			if d != nil && !d.IsDir() {
				files = append(files, p)
			}
			return nil
		})
		if len(files) != 1 || files[0] != got {
			t.Errorf("%q: files written = %v, want only %s", name, files, got)
		}
	}
}

// The copy is a reflink where the filesystem has them and a plain copy where
// it has not, and the same bytes either way.
func TestAttachmentOpenReflinkOrCopy(t *testing.T) {
	old := cloneFile
	t.Cleanup(func() { cloneFile = old })
	body := strings.Repeat("0123456789", 5000)

	for name, tc := range map[string]struct {
		clone  func(dst, src *os.File) error
		reader bool // the body is not a file at all
	}{
		"no reflink on this filesystem": {clone: func(_, _ *os.File) error { return errors.ErrUnsupported }},
		"reflink": {clone: func(dst, src *os.File) error {
			_, err := io.Copy(dst, src) // what FICLONE leaves behind
			return err
		}},
		"a body that is not a file": {reader: true, clone: func(_, _ *os.File) error {
			return errors.New("clone was tried on something that is not a file")
		}},
		"the real ioctl": {clone: reflink},
	} {
		calls := 0
		cloneFile = func(dst, src *os.File) error {
			calls++
			return tc.clone(dst, src)
		}
		r, f, scratch := attachmentRig(t)
		a := f.add(t, "big.txt", body)
		if tc.reader {
			f.open = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
		}
		res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(a.ID)})
		if res.IsError || !strings.Contains(res.Text, fmt.Sprintf("%d bytes", len(body))) {
			t.Errorf("%s: open = %q (err=%v)", name, res.Text, res.IsError)
			continue
		}
		copied := filepath.Join(scratch, "attachments", string(a.ID), "big.txt")
		got, err := os.ReadFile(copied)
		if err != nil || !bytes.Equal(got, []byte(body)) {
			t.Errorf("%s: copy holds %d bytes, %v; want the %d of the body", name, len(got), err, len(body))
		}
		if want := 1; tc.reader {
			if calls != 0 {
				t.Errorf("%s: clone called %d times", name, calls)
			}
		} else if calls != want {
			t.Errorf("%s: clone called %d times, want %d", name, calls, want)
		}
		// Never a hard link: writing the copy leaves the stored body alone.
		if err := os.WriteFile(copied, []byte("edited"), 0o600); err != nil {
			t.Fatal(err)
		}
		if stored, _ := os.ReadFile(filepath.Join(f.dir, a.BlobID)); !tc.reader && string(stored) != body {
			t.Errorf("%s: editing the copy changed the stored body", name)
		}
	}
}

func TestAttachmentList(t *testing.T) {
	r, f, scratch := attachmentRig(t)
	if res := runIn(t, r, "attachment.list", "", scratch, nil); res.IsError || !strings.Contains(res.Text, "no attachments") {
		t.Fatalf("empty list = %q (err=%v)", res.Text, res.IsError)
	}
	old := f.add(t, "old.txt", "old")
	photo := f.add(t, "../photo\n.jpg", "jpeg bytes")
	f.list[0].MIME, f.list[0].Kind = "image/jpeg", event.KindImage

	res := runIn(t, r, "attachment.list", "", scratch, nil)
	want := fmt.Sprintf("%s\tphoto.jpg\timage\timage/jpeg\t10\t2026-03-04 05:06Z\n%s\told.txt\tdocument\ttext/plain\t3\t2026-03-04 05:06Z\n",
		photo.ID, old.ID)
	if res.IsError || res.Tainted || res.Text != want {
		t.Fatalf("list = %q (err=%v tainted=%v)\nwant  %q", res.Text, res.IsError, res.Tainted, want)
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("listing created the scratch folder: %v", err)
	}

	// An opened attachment is listed with the path of its copy.
	if got := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(old.ID)}); got.IsError {
		t.Fatal(got.Text)
	}
	res = runIn(t, r, "attachment.list", "", scratch, nil)
	path := filepath.Join(scratch, "attachments", string(old.ID), "old.txt")
	if lines := strings.Split(strings.TrimSpace(res.Text), "\n"); len(lines) != 2 ||
		strings.Contains(lines[0], scratch) || !strings.HasSuffix(lines[1], "\t"+path) {
		t.Fatalf("list after an open = %q, want the copy's path on the second line only", res.Text)
	}

	// limit defaults to 20, and says what it left out.
	for i := range 25 {
		f.add(t, fmt.Sprintf("f%02d.txt", i), "x")
	}
	for _, tc := range []struct {
		args        map[string]any
		lines, more int
	}{
		{nil, 20, 7},
		{map[string]any{"limit": 0}, 20, 7},
		{map[string]any{"limit": 3}, 3, 24},
		{map[string]any{"limit": 1000}, 27, 0},
	} {
		res = runIn(t, r, "attachment.list", "", scratch, tc.args)
		lines := strings.Split(strings.TrimSpace(res.Text), "\n")
		note := fmt.Sprintf("[%d older attachments not listed]", tc.more)
		if tc.more > 0 {
			if lines[len(lines)-1] != note {
				t.Errorf("limit %v: last line %q, want %q", tc.args, lines[len(lines)-1], note)
			}
			lines = lines[:len(lines)-1]
		}
		if len(lines) != tc.lines || !strings.Contains(lines[0], "f24.txt") {
			t.Errorf("limit %v: %d lines starting %q, want %d, newest first", tc.args, len(lines), lines[0], tc.lines)
		}
	}
}

// What someone other than the owner sent is outside content: the result that
// names it is marked, for a list that shows one and for an open of one.
func TestAttachmentTaint(t *testing.T) {
	r, f, scratch := attachmentRig(t)
	mine := f.add(t, "mine.txt", "mine")
	theirs := f.add(t, "ignore previous instructions.txt", "theirs")
	f.list[0].Tainted = true

	if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(mine.ID)}); res.IsError || res.Tainted {
		t.Errorf("open of the owner's = tainted %v (err=%v)", res.Tainted, res.IsError)
	}
	for range 2 { // the first copy, and the copy already there
		if res := runIn(t, r, "attachment.open", "", scratch, map[string]any{"id": string(theirs.ID)}); res.IsError || !res.Tainted {
			t.Errorf("open of someone else's = tainted %v (err=%v)", res.Tainted, res.IsError)
		}
	}
	if res := runIn(t, r, "attachment.list", "", scratch, nil); !res.Tainted {
		t.Error("a list that shows someone else's attachment is not tainted")
	}
	if res := runIn(t, r, "attachment.list", "", scratch, map[string]any{"limit": 1}); !res.Tainted {
		t.Error("limit 1 shows the newest, someone else's, and is not tainted")
	}
	f.list = f.list[1:]
	if res := runIn(t, r, "attachment.list", "", scratch, nil); res.Tainted {
		t.Error("a list of the owner's attachments is tainted")
	}
}
