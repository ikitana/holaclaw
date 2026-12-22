package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"holaclaw/internal/event"
)

// ListEventsAfter is one statement per combination of its two filters: each
// one pages the same rows the others would, with and without a limit.
func TestListEventsAfterFilters(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	a := mustSession(t, s, "main/tg-main/a")
	b := mustSession(t, s, "main/tg-main/b")
	start := time.Now().UTC().Add(-time.Minute)
	for i, sess := range []event.ID{a.ID, b.ID, a.ID, "", a.ID, b.ID} {
		emitAt(t, s, sess, event.NewID(), event.RunStarted, start.Add(time.Duration(i)*time.Second))
	}
	all, err := s.ListEventsAfter(ctx, "", "", 0)
	if err != nil || len(all) != 6 {
		t.Fatalf("all = %d events, err %v", len(all), err)
	}
	if !slices.IsSortedFunc(all, func(x, y event.Event) int { return compareIDs(x.ID, y.ID) }) {
		t.Fatalf("events are not in id order: %+v", all)
	}

	for _, after := range []event.ID{"", all[1].ID, all[5].ID} {
		for _, sess := range []event.ID{"", a.ID, "no-such-session"} {
			for _, limit := range []int{0, -1, 1, 2, 10} {
				var want []event.ID
				for _, e := range all {
					if (after == "" || e.ID > after) && (sess == "" || e.SessionID == sess) &&
						(limit <= 0 || len(want) < limit) {
						want = append(want, e.ID)
					}
				}
				name := fmt.Sprintf("after=%t session=%s limit=%d", after != "", sess, limit)
				got, err := s.ListEventsAfter(ctx, after, sess, limit)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				if ids := eventIDs(got); !slices.Equal(ids, want) {
					t.Errorf("%s: got %v, want %v", name, ids, want)
				}
			}
		}
	}

	// Every combination reports a failing read.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, after := range []event.ID{"", all[1].ID} {
		for _, sess := range []event.ID{"", a.ID} {
			if _, err := s.ListEventsAfter(ctx, after, sess, 0); err == nil {
				t.Errorf("after=%t session=%s: no error from a closed store", after != "", sess)
			}
		}
	}
}

func compareIDs(x, y event.ID) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

func eventIDs(evs []event.Event) []event.ID {
	var out []event.ID
	for _, e := range evs {
		out = append(out, e.ID)
	}
	return out
}

func messageIDs(msgs []event.Message) []event.ID {
	var out []event.ID
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

// ListMessages with and without a cursor, with and without a limit. A cursor
// that is no stored message is compared as an id.
func TestListMessagesFilters(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "main/tg-main/msgs")
	other := mustSession(t, s, "main/tg-main/other")
	trace := event.NewID()
	var ids []event.ID
	for i := range 4 {
		m := msg(sess.ID, trace, event.RoleUser, fmt.Sprint("m", i))
		if _, err := s.AppendMessage(ctx, m, false); err != nil {
			t.Fatalf("append: %v", err)
		}
		ids = append(ids, m.ID)
	}
	// Neither a mailbox entry nor another session's message is listed.
	if _, err := s.AppendMessage(ctx, msg(sess.ID, trace, event.RoleUser, "queued"), true); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := s.AppendMessage(ctx, msg(other.ID, trace, event.RoleUser, "elsewhere"), false); err != nil {
		t.Fatalf("append: %v", err)
	}
	// Ids that are no message: one before the transcript, one past its end.
	before, past := event.NewIDAt(time.Now().Add(-time.Hour)), event.NewIDAt(time.Now().Add(time.Hour))

	cases := []struct {
		name  string
		after event.ID
		limit int
		want  []event.ID
	}{
		{"all", "", 0, ids},
		{"negative limit", "", -1, ids},
		{"limit", "", 2, ids[:2]},
		{"limit past the end", "", 10, ids},
		{"after", ids[0], 0, ids[1:]},
		{"after with limit", ids[0], 2, ids[1:3]},
		{"after the last", ids[3], 0, nil},
		{"after an unknown id before the transcript", before, 0, ids},
		{"after an unknown id with limit", before, 1, ids[:1]},
		{"after an unknown id past the end", past, 0, nil},
	}
	for _, tc := range cases {
		got, err := s.ListMessages(ctx, sess.ID, tc.after, tc.limit)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if g := messageIDs(got); !slices.Equal(g, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, g, tc.want)
		}
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, after := range []event.ID{"", ids[0]} {
		if _, err := s.ListMessages(ctx, sess.ID, after, 0); err == nil {
			t.Errorf("after=%t: no error from a closed store", after != "")
		}
	}
}

// LastMessages reads every session when none is named, and only the named
// ones otherwise.
func TestLastMessagesFilters(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	trace := event.NewID()
	last := map[event.ID]event.ID{}
	var sessions []event.ID
	for _, key := range []string{"a", "b", "c"} {
		sess := mustSession(t, s, "main/tg-main/"+key)
		m := msg(sess.ID, trace, event.RoleUser, key)
		if _, err := s.AppendMessage(ctx, m, false); err != nil {
			t.Fatalf("append: %v", err)
		}
		sessions, last[sess.ID] = append(sessions, sess.ID), m.ID
	}
	a, b, c := sessions[0], sessions[1], sessions[2]

	cases := []struct {
		name string
		ids  []event.ID
		want []event.ID
	}{
		{"no ids", nil, []event.ID{a, b, c}},
		{"empty list", []event.ID{}, []event.ID{a, b, c}},
		{"one", []event.ID{b}, []event.ID{b}},
		{"two", []event.ID{c, a}, []event.ID{a, c}},
		{"one twice", []event.ID{a, a}, []event.ID{a}},
		{"unknown", []event.ID{"no-such-session"}, nil},
		{"known and unknown", []event.ID{"no-such-session", c}, []event.ID{c}},
	}
	for _, tc := range cases {
		got, err := s.LastMessages(ctx, tc.ids...)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %d sessions, want %d", tc.name, len(got), len(tc.want))
		}
		for _, id := range tc.want {
			if got[id].ID != last[id] {
				t.Errorf("%s: session %s = %s, want %s", tc.name, id, got[id].ID, last[id])
			}
		}
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LastMessages(ctx, a); err == nil {
		t.Error("no error from a closed store")
	}
}

// An empty IN list matches nothing, as it did when the lists were built by
// hand: sqlc writes it as IN (NULL).
func TestEmptyInListMatchesNothing(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if _, _, err := s.EnsureRoom(ctx, "tg", "-100", time.Now()); err != nil {
		t.Fatalf("ensure room: %v", err)
	}
	owners, rooms, err := aliasOwners(ctx, s.db, "tg", nil)
	if err != nil || len(owners) != 0 || len(rooms) != 0 {
		t.Errorf("alias owners = %v, %v, err %v", owners, rooms, err)
	}
	owners, _, err = aliasOwners(ctx, s.db, "tg", []string{"-100", "7"})
	if err != nil || len(owners) != 1 || owners["-100"] == "" {
		t.Errorf("alias owners = %v, err %v", owners, err)
	}
	// The channel is bound before a list of several aliases, and each keeps
	// its place: the same aliases on another channel are other bindings.
	if _, _, err := s.EnsureRoom(ctx, "tg", "-200", time.Now()); err != nil {
		t.Fatalf("ensure room: %v", err)
	}
	other, _, err := s.EnsureRoom(ctx, "wa", "-200", time.Now())
	if err != nil {
		t.Fatalf("ensure room: %v", err)
	}
	owners, rooms, err = aliasOwners(ctx, s.db, "tg", []string{"7", "-200", "-100"})
	if err != nil || len(owners) != 2 || owners["-100"] == "" || owners["-200"] == "" ||
		owners["-200"] == other.ID || !rooms[owners["-100"]] {
		t.Errorf("alias owners on tg = %v, %v, err %v", owners, rooms, err)
	}
	owners, _, err = aliasOwners(ctx, s.db, "wa", []string{"-100", "-200", "7"})
	if err != nil || len(owners) != 1 || owners["-200"] != other.ID {
		t.Errorf("alias owners on wa = %v, err %v", owners, err)
	}

	sess := mustSession(t, s, "main/tg-main/a")
	if _, err := s.AppendMessage(ctx, msg(sess.ID, event.NewID(), event.RoleUser, "hi"), false); err != nil {
		t.Fatalf("append: %v", err)
	}
	rows, err := s.q().ListLastMessagesOfSessions(ctx, nil)
	if err != nil || len(rows) != 0 {
		t.Errorf("last messages of no sessions = %v, err %v", rows, err)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := aliasOwners(ctx, s.db, "tg", []string{"-100"}); err == nil {
		t.Error("no error from a closed store")
	}
}
