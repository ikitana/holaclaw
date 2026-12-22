package approval

import (
	"context"
	"slices"
	"testing"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// Each status, with and without a requester, is its own statement: every
// combination is checked, with and without a limit, against the same rows.
func TestListAndCountEveryFilterCombination(t *testing.T) {
	now := time.Now()
	s, _ := newService(t, WithNow(func() time.Time { now = now.Add(time.Second); return now }))
	ctx := context.Background()

	type row struct {
		id       event.ID
		reqs     []event.ID
		resolved bool
	}
	var rows []row // oldest first
	for _, r := range []row{
		{reqs: []event.ID{"alice"}},
		{reqs: []event.ID{"alice", "bob"}, resolved: true},
		{reqs: []event.ID{"bob"}},
		{reqs: []event.ID{"alice"}, resolved: true},
		{reqs: []event.ID{"bob"}, resolved: true},
		{reqs: []event.ID{"alice", "bob"}},
		{reqs: []event.ID{"alice"}},
	} {
		a, err := s.insert(ctx, tool.Approval{Requesters: r.reqs, Agent: "a", Tool: "sh"})
		if err != nil {
			t.Fatal(err)
		}
		if r.resolved {
			if _, err := s.Resolve(ctx, a.ID, false, "", r.reqs[0]); err != nil {
				t.Fatal(err)
			}
		}
		r.id = a.ID
		rows = append(rows, r)
	}

	want := func(f Filter) []event.ID {
		var out []event.ID
		for _, r := range rows {
			if f.Status == Resolved && !r.resolved || (f.Status == "" || f.Status == Pending) && r.resolved {
				continue
			}
			if f.Requester != "" && !slices.Contains(r.reqs, f.Requester) {
				continue
			}
			out = append(out, r.id)
		}
		return out
	}

	for _, status := range []Status{"", Pending, Resolved, All} {
		for _, requester := range []event.ID{"", "alice", "bob", "carol"} {
			f := Filter{Status: status, Requester: requester}
			all := want(f)
			if n, err := s.Count(ctx, f); err != nil || n != len(all) {
				t.Errorf("count %+v = %d, %v; want %d", f, n, err, len(all))
			}
			for _, limit := range []int{0, 1, 2, 100} {
				f.Limit = limit
				exp := all
				if limit > 0 && limit < len(exp) {
					exp = exp[len(exp)-limit:] // the newest, still oldest first
				}
				list, err := s.List(ctx, f)
				if err != nil {
					t.Fatalf("list %+v: %v", f, err)
				}
				var got []event.ID
				for _, a := range list {
					got = append(got, a.ID)
				}
				if !slices.Equal(got, exp) {
					t.Errorf("list %+v = %q, want %q", f, got, exp)
				}
				for _, a := range list {
					if f.Requester != "" && !slices.Contains(a.Requesters, f.Requester) {
						t.Errorf("list %+v returned %s of %q", f, a.ID, a.Requesters)
					}
				}
			}
		}
	}
}

// A closed database fails every list and count, whichever statement runs.
func TestListAndCountReportADBError(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	_ = s.db.Close()
	for _, status := range []Status{Pending, Resolved, All} {
		for _, requester := range []event.ID{"", "alice"} {
			f := Filter{Status: status, Requester: requester}
			if _, err := s.List(ctx, f); err == nil {
				t.Errorf("list %+v on a closed database succeeded", f)
			}
			if _, err := s.Count(ctx, f); err == nil {
				t.Errorf("count %+v on a closed database succeeded", f)
			}
		}
	}
	if _, err := s.PersonalGrants(ctx, ""); err == nil {
		t.Error("everyone's grants on a closed database succeeded")
	}
	if _, err := s.PersonalGrants(ctx, "u1"); err == nil {
		t.Error("u1's grants on a closed database succeeded")
	}
	if _, err := s.FlushGrants(ctx, ""); err == nil {
		t.Error("flush all on a closed database succeeded")
	}
	if _, err := s.FlushGrants(ctx, "u1"); err == nil {
		t.Error("flush u1 on a closed database succeeded")
	}
}
