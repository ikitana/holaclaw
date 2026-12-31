package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // files.read checks that a GIF decodes
	_ "image/jpeg" // and a JPEG
	_ "image/png"  // and a PNG
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"holaclaw/internal/provider"
	"holaclaw/internal/scratch"
	"holaclaw/internal/tool"
)

const (
	// maxReadBytes is the cap on one files.read result.
	maxReadBytes = 16 << 10
	// maxScanBytes is how much of a file read ever touches, whatever the
	// offset/limit asked for.
	maxScanBytes = 8 << 20
	// maxWriteBytes is the cap on one files.write body.
	maxWriteBytes = 1 << 20
	// maxListEntries is the cap on one files.list result.
	maxListEntries = 200
	// sniffBytes is how much of a file is inspected for NUL bytes.
	sniffBytes = 8000
	// maxImageBytes is the cap on an image files.read shows to the model, the
	// same as for an image someone sends (docs/models.md §6).
	maxImageBytes = 8 << 20
	// maxImagePixels is the cap on the size of an image files.read decodes
	// to check it, so a small file cannot ask for gigabytes of pixels.
	maxImagePixels = 32 << 20
)

// filesRead reads a text file from the workspace or the scratch folder, or
// shows an image in them to a model that reads images.
type filesRead struct{}

func (filesRead) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "files.read",
		Description: "Read a text file, or view an image. " +
			"offset is the first line to return, and line 1 is the first line of the file. " +
			"limit is the number of lines to return. " +
			"The default is the full file. " +
			"The tool returns a maximum of 16 KB of text.",
		Parameters: object{
			Properties: map[string]prop{"path": {Type: tString}, "offset": {Type: tInteger}, "limit": {Type: tInteger}},
			Required:   []string{"path"},
		}.raw(),
	}
}

func (filesRead) Risk() tool.Risk { return tool.RiskRead }

func (filesRead) Run(_ context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("bad arguments: %v", err), nil
	}
	at, err := openPath(c, a.Path)
	if err != nil {
		return errf("%v", err), nil
	}
	defer at.root.Close() //nolint:errcheck // read-only

	f, err := at.root.Open(at.rel)
	if err != nil {
		return jailErr("files.read", a.Path, err), nil
	}
	defer f.Close() //nolint:errcheck // read-only
	if st, err := f.Stat(); err == nil && st.IsDir() {
		return errf("files.read: %s is a directory; use files.list", a.Path), nil
	}
	// One byte past the image cap tells an image at the cap from one over it.
	body, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return errf("files.read: %s: %v", a.Path, err), nil
	}
	if mt := imageMIME(body); mt != "" {
		return readImage(c, a.Path, at, mt, body), nil
	}
	if len(body) > maxScanBytes {
		body = body[:maxScanBytes]
	}
	head := body
	if len(head) > sniffBytes {
		head = head[:sniffBytes]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return errf("files.read: %s looks binary; use attach to send it", a.Path), nil
	}
	if a.Offset > 1 || a.Limit > 0 {
		body = selectLines(body, a.Offset, a.Limit)
	}
	// The workspace and the scratch folder are the agent's own, but a copy
	// of an attachment holds what someone sent, and a file that fetch saved
	// what a server returned.
	return tool.Result{Text: capText(string(body), maxReadBytes), Tainted: at.outside()}, nil
}

// imageMIME is the type of an image a chat model takes, found from the
// content, never the file name; "" for anything else.
func imageMIME(body []byte) string {
	switch mt := http.DetectContentType(body); mt {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return mt
	}
	return ""
}

// readImage is the result of files.read on an image: the image itself for a
// model that reads images, and an error that says what is left otherwise.
func readImage(c tool.Call, path string, at place, mt string, body []byte) tool.Result {
	switch {
	case !c.Vision:
		return errf("files.read: %s is an image, and this model cannot view images; use exec to process the file", path)
	case len(body) > maxImageBytes:
		return errf("files.read: %s is an image over the cap of %d bytes; use exec to make it smaller", path, maxImageBytes)
	}
	if err := checkImage(mt, body); err != nil {
		return errf("files.read: %s is an image (%s) that cannot be shown: %v", path, mt, err)
	}
	// As for text: the image of a copy of an attachment is what someone sent.
	return tool.Result{
		Text:    fmt.Sprintf("%s is an image (%s, %d bytes)", at.shown, mt, len(body)),
		Images:  []tool.Image{{Name: safeName(at.shown), MIME: mt, Data: body}},
		Tainted: at.outside(),
	}
}

// checkImage refuses an image that is cut short or corrupt. A provider
// rejects the whole request for one, and a stored image is sent again on
// every later turn. PNG, JPEG and GIF are decoded; the standard library
// decodes no WebP, so only its declared length is checked.
func checkImage(mt string, body []byte) error {
	if mt == "image/webp" {
		// RIFF: "RIFF", the length of what follows, "WEBP".
		if len(body) < 12 || int64(binary.LittleEndian.Uint32(body[4:8]))+8 > int64(len(body)) {
			return errors.New("the file is cut short")
		}
		return nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		return err
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return fmt.Errorf("%dx%d is over the cap of %d pixels; use exec to make it smaller", cfg.Width, cfg.Height, maxImagePixels)
	}
	_, _, err = image.Decode(bytes.NewReader(body))
	return err
}

// selectLines keeps limit lines starting at the 1-based offset (0 or 1 means
// the first line; limit 0 means to the end).
func selectLines(body []byte, offset, limit int) []byte {
	if offset < 1 {
		offset = 1
	}
	lines := strings.SplitAfter(string(body), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	if offset-1 >= len(lines) {
		return nil
	}
	lines = lines[offset-1:]
	if limit > 0 && limit < len(lines) {
		lines = lines[:limit]
	}
	return []byte(strings.Join(lines, ""))
}

// filesWrite creates or appends to a file in the workspace or the scratch
// folder.
type filesWrite struct{}

func (filesWrite) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "files.write",
		Description: "Write a text file. " +
			"The tool creates the parent folders. " +
			"The tool replaces a file that has the same path. " +
			"Set append to true to add content at the end of that file instead. " +
			"content has a maximum of 1 MB for each call.",
		Parameters: object{
			Properties: map[string]prop{"path": {Type: tString}, "content": {Type: tString}, "append": {Type: tBoolean}},
			Required:   []string{"path", "content"},
		}.raw(),
	}
}

func (filesWrite) Risk() tool.Risk { return tool.RiskWrite }

func (filesWrite) Run(_ context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Append  bool   `json:"append"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("bad arguments: %v", err), nil
	}
	if len(a.Content) > maxWriteBytes {
		return errf("files.write: content is %d bytes, cap is %d; write it in parts", len(a.Content), maxWriteBytes), nil
	}
	at, err := openPath(c, a.Path)
	if err != nil {
		return errf("%v", err), nil
	}
	root, p := at.root, at.rel
	defer root.Close() //nolint:errcheck // the write is fsync-free anyway

	if dir := filepath.Dir(p); dir != "." {
		if err := root.MkdirAll(dir, 0o750); err != nil {
			return jailErr("files.write", a.Path, err), nil
		}
	}
	flags := os.O_WRONLY | os.O_CREATE
	if a.Append {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := root.OpenFile(p, flags, 0o640)
	if err != nil {
		return jailErr("files.write", a.Path, err), nil
	}
	n, werr := f.WriteString(a.Content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return errf("files.write: %s: %v", a.Path, werr), nil
	}
	verb := "wrote"
	if a.Append {
		verb = "appended"
	}
	return tool.Result{Text: fmt.Sprintf("%s %d bytes to %s", verb, n, at.shown)}, nil
}

// filesList lists one directory level of the workspace or the scratch folder.
type filesList struct{}

func (filesList) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "files.list",
		Description: "List the files and folders in one folder. " +
			"The list does not include the contents of those folders. " +
			"Each file line shows the name and the size in bytes. " +
			"Each folder name ends with /. " +
			"path is the folder to list, and the default is your scratch folder.",
		Parameters: object{Properties: map[string]prop{"path": {Type: tString}}}.raw(),
	}
}

func (filesList) Risk() tool.Risk { return tool.RiskRead }

func (filesList) Run(_ context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("bad arguments: %v", err), nil
	}
	if strings.TrimSpace(a.Path) == "" {
		a.Path = "."
	}
	at, err := openPath(c, a.Path)
	if err != nil {
		return errf("%v", err), nil
	}
	p := at.shown
	defer at.root.Close() //nolint:errcheck // read-only

	d, err := at.root.Open(at.rel)
	if err != nil {
		return jailErr("files.list", p, err), nil
	}
	defer d.Close() //nolint:errcheck // read-only
	ents, err := d.ReadDir(-1)
	if err != nil {
		return errf("files.list: %s is not a directory", p), nil
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	total := len(ents)
	if len(ents) > maxListEntries {
		ents = ents[:maxListEntries]
	}
	var b strings.Builder
	for _, e := range ents {
		if e.IsDir() {
			fmt.Fprintf(&b, "%s/\n", e.Name())
			continue
		}
		size := int64(-1)
		if fi, err := e.Info(); err == nil {
			size = fi.Size()
		}
		fmt.Fprintf(&b, "%s\t%d\n", e.Name(), size)
	}
	if total > len(ents) {
		fmt.Fprintf(&b, "[%d more entries not listed]\n", total-len(ents))
	}
	if total == 0 {
		b.WriteString("(empty)\n")
	}
	return tool.Result{Text: capText(b.String(), maxReadBytes)}, nil
}

// filesRm deletes a file or a folder of the workspace or the scratch folder:
// the one tool that deletes, and never a whole folder of the two.
type filesRm struct{}

func (filesRm) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "files.rm",
		Description: "Delete a file, or a folder and all its contents. " +
			"You cannot recover a deleted file.",
		Parameters: object{
			Properties: map[string]prop{"path": {Type: tString}},
			Required:   []string{"path"},
		}.raw(),
	}
}

func (filesRm) Risk() tool.Risk { return tool.RiskWrite }

func (filesRm) Run(_ context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("bad arguments: %v", err), nil
	}
	at, err := openPath(c, a.Path)
	if err != nil {
		return errf("%v", err), nil
	}
	defer at.root.Close() //nolint:errcheck // nothing is written through it

	if at.rel == "." {
		return errf("files.rm: %s is the whole folder: name what to delete in it", at.shown), nil
	}
	if _, err := at.root.Lstat(at.rel); err != nil {
		return jailErr("files.rm", at.shown, err), nil
	}
	if err := scratch.RemoveAll(at.root, at.rel); err != nil {
		return jailErr("files.rm", at.shown, err), nil
	}
	return tool.Result{Text: "deleted " + at.shown}, nil
}
