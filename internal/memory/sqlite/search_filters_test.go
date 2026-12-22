package sqlite

import (
	"context"
	"slices"
	"testing"

	"holaclaw/internal/memory"
)

// TestSearchFilterCombinations runs every statement behind Search with every
// combination of its optional filters: no layer, one, both, and with or
// without the person the item is about.
func TestSearchFilterCombinations(t *testing.T) {
	emb := &fakeEmbedder{}
	s, _ := newStore(t, Options{Embedder: emb, EmbedModel: model("embed-1")})
	ctx := context.Background()
	for _, c := range []struct {
		layer     memory.Layer
		partition string
		text      string
		about     string
	}{
		{memory.LayerNote, "dm/a", "alice note coffee", "Alice"},
		{memory.LayerNote, "dm/a", "plain note coffee", ""},
		{memory.LayerRecall, "dm/a", "alice recall coffee", "Alice"},
		{memory.LayerRecall, "dm/a", "plain recall coffee", ""},
		{memory.LayerNote, "dm/b", "other note coffee", "Alice"}, // never visible from dm/a
	} {
		if _, err := s.Write(ctx, memory.Item{
			Layer: c.layer, Text: c.text, About: c.about, Prov: prov(c.partition),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	note, recall := memory.LayerNote, memory.LayerRecall
	for _, c := range []struct {
		name   string
		layers []memory.Layer
		about  string
		want   []string
	}{
		{"no filter", nil, "", []string{"alice note coffee", "alice recall coffee", "plain note coffee", "plain recall coffee"}},
		{"empty layers", []memory.Layer{}, "", []string{"alice note coffee", "alice recall coffee", "plain note coffee", "plain recall coffee"}},
		{"about", nil, "alice", []string{"alice note coffee", "alice recall coffee"}},
		{"blank about", nil, "  ", []string{"alice note coffee", "alice recall coffee", "plain note coffee", "plain recall coffee"}},
		{"unknown about", nil, "nobody", nil},
		{"note", []memory.Layer{note}, "", []string{"alice note coffee", "plain note coffee"}},
		{"recall", []memory.Layer{recall}, "", []string{"alice recall coffee", "plain recall coffee"}},
		{"both layers", []memory.Layer{note, recall}, "", []string{"alice note coffee", "alice recall coffee", "plain note coffee", "plain recall coffee"}},
		{"note and about", []memory.Layer{note}, "ALICE", []string{"alice note coffee"}},
		{"recall and about", []memory.Layer{recall}, "alice", []string{"alice recall coffee"}},
		{"both layers and about", []memory.Layer{note, recall}, "alice", []string{"alice note coffee", "alice recall coffee"}},
		{"unknown layer", []memory.Layer{"nope"}, "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := memory.Query{Agent: "main", Partition: "dm/a", Layers: c.layers, About: c.about}

			recent, err := s.recentItems(ctx, q)
			if err != nil {
				t.Fatalf("recentItems: %v", err)
			}
			if got := itemTexts(recent); !slices.Equal(got, c.want) {
				t.Errorf("recent = %v, want %v", got, c.want)
			}

			rows, err := s.matchItems(ctx, q, ftsQuery("coffee"))
			if err != nil {
				t.Fatalf("matchItems: %v", err)
			}
			var matched []string
			for _, r := range rows {
				if r.Score >= 0 {
					t.Errorf("bm25 of %q = %v, want negative", r.Text, r.Score)
				}
				matched = append(matched, r.Text)
			}
			slices.Sort(matched)
			if !slices.Equal(matched, c.want) {
				t.Errorf("matched = %v, want %v", matched, c.want)
			}

			embedded, err := s.embeddedItems(ctx, q)
			if err != nil {
				t.Fatalf("embeddedItems: %v", err)
			}
			if got := itemTexts(embedded); !slices.Equal(got, c.want) {
				t.Errorf("embedded = %v, want %v", got, c.want)
			}

			// And through Search, with and without a text to match.
			for _, text := range []string{"", "coffee"} {
				q.Text, q.Limit = text, 10
				hits, err := s.Search(ctx, q)
				if err != nil {
					t.Fatalf("Search(%q): %v", text, err)
				}
				got := texts(hits)
				slices.Sort(got)
				if !slices.Equal(got, c.want) {
					t.Errorf("Search(%q) = %v, want %v", text, got, c.want)
				}
			}
		})
	}
}

func itemTexts(items []memory.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Text)
	}
	slices.Sort(out)
	return out
}

func TestVectorsRoundTrip(t *testing.T) {
	emb := &fakeEmbedder{}
	s, _ := newStore(t, Options{Embedder: emb, EmbedModel: model("embed-1")})
	ctx := context.Background()
	a := write(t, s, memory.LayerNote, "dm/a", "first", memory.VisOrigin)
	b := write(t, s, memory.LayerNote, "dm/a", "second", memory.VisOrigin)
	va, vb := []float32{0.25, -1.5, 3}, []float32{1e-7, 0, -42}
	s.storeVector(ctx, a, va)
	s.storeVector(ctx, b, vb)

	got := s.loadVectors(ctx, []string{string(a), string(b), "missing"})
	if len(got) != 2 || !slices.Equal(got[string(a)], va) || !slices.Equal(got[string(b)], vb) {
		t.Fatalf("loadVectors = %v", got)
	}
	if got := s.loadVectors(ctx, []string{string(a)}); len(got) != 1 || !slices.Equal(got[string(a)], va) {
		t.Fatalf("loadVectors(one id) = %v", got)
	}
	// No ids is no vectors, not every vector.
	if got := s.loadVectors(ctx, nil); len(got) != 0 {
		t.Fatalf("loadVectors(no ids) = %v", got)
	}

	s.cachePut(ctx, "some text", va)
	if v, ok := s.cacheGet(ctx, "some text"); !ok || !slices.Equal(v, va) {
		t.Fatalf("cacheGet = %v %v", v, ok)
	}
	if _, ok := s.cacheGet(ctx, "other text"); ok {
		t.Fatal("cacheGet hit for a text never cached")
	}
}
