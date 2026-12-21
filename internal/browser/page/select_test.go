package page

import (
	"encoding/json"
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
)

// The node is resolved into an isolated world of its own frame: the one the
// observation recorded, or else the top frame of the target, which is tried
// first. Nothing reaches the main world.
func TestResolveIsolated(t *testing.T) {
	for _, tc := range []struct {
		name      string
		frame     string
		wantFrame string
		treeAsked bool
	}{
		{"the observed frame", "F2", "F2", false},
		{"the top frame first", "", "F1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCDP(t)
			f.result("Page.getFrameTree", map[string]any{"frameTree": map[string]any{
				"frame":       map[string]any{"id": "F1"},
				"childFrames": []any{map[string]any{"frame": map[string]any{"id": "F2"}}},
			}})
			f.result("Page.createIsolatedWorld", map[string]any{"executionContextId": 7})
			f.result("DOM.resolveNode", map[string]any{"object": map[string]any{"objectId": "O1"}})

			obj, err := resolveIsolated(t.Context(), f.conn.Session("S1"), elemRef{frame: tc.frame, backend: 42})
			if err != nil || obj != "O1" {
				t.Fatalf("resolveIsolated = %q, %v", obj, err)
			}
			if _, asked := f.sent("Page.getFrameTree"); asked != tc.treeAsked {
				t.Errorf("frame tree asked = %v, want %v", asked, tc.treeAsked)
			}
			raw, _ := f.sent("Page.createIsolatedWorld")
			var world struct {
				FrameID   string `json:"frameId"`
				WorldName string `json:"worldName"`
			}
			_ = json.Unmarshal(raw, &world)
			if world.FrameID != tc.wantFrame || world.WorldName == "" || strings.Contains(world.WorldName, "holaclaw") {
				t.Errorf("world = %+v, want a bland one in %s", world, tc.wantFrame)
			}
			raw, _ = f.sent("DOM.resolveNode")
			var node struct {
				BackendNodeID      int64 `json:"backendNodeId"`
				ExecutionContextID int64 `json:"executionContextId"`
			}
			_ = json.Unmarshal(raw, &node)
			if node.BackendNodeID != 42 || node.ExecutionContextID != 7 {
				t.Errorf("resolveNode = %+v, want node 42 in the isolated world", node)
			}
		})
	}
}

// A node no frame resolves is a stale ref: the page it came from is gone.
func TestResolveIsolatedNoObject(t *testing.T) {
	f := newFakeCDP(t)
	f.result("Page.createIsolatedWorld", map[string]any{"executionContextId": 7})
	_, err := resolveIsolated(t.Context(), f.conn.Session("S1"), elemRef{frame: "F1", backend: 42})
	if !isCode(err, proto.ErrStaleRef) {
		t.Fatalf("err = %v, want stale_ref", err)
	}
}
