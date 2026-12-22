package sqlite

import (
	"context"
	"sort"
	"strings"
	"unicode"

	"holaclaw/internal/memory"
	"holaclaw/internal/memory/sqlite/memdb"
)

// Retrieval is deterministic and calls no chat model (docs/memory.md): FTS5
// BM25 candidates ∪ vector candidates, each normalised to 0..1, combined,
// multiplied by the recency decay and diversified with MMR down to the
// injection cap. The same query twice yields the same order.

// candidateK is how many candidates each channel contributes before merging.
const candidateK = 50

// maxFTSTerms bounds a sanitised query, so a pathological prompt cannot build
// a pathological MATCH expression.
const maxFTSTerms = 16

// ftsQuery turns arbitrary user text into a safe FTS5 MATCH expression: every
// non-word rune is a separator, so quotes, `*`, `^`, `:`, `-` and parentheses
// cannot reach the parser; the FTS5 keywords (AND, OR, NOT, NEAR) are dropped
// rather than honoured; each remaining term is double-quoted as a literal and
// the terms are OR-joined. It returns "" when nothing survives, which the
// caller turns into a recency-only listing.
func ftsQuery(text string) string {
	terms := make([]string, 0, maxFTSTerms)
	for _, w := range strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		switch strings.ToUpper(w) {
		case "AND", "OR", "NOT", "NEAR":
			continue
		}
		if r := []rune(w); len(r) > 64 {
			w = string(r[:64])
		}
		terms = append(terms, `"`+w+`"`)
		if len(terms) == maxFTSTerms {
			break
		}
	}
	return strings.Join(terms, " OR ")
}

// candidate is one row in flight through scoring.
type candidate struct {
	item memory.Item
	fts  float64 // -bm25: higher is better
	vec  float64 // cosine
	hasF bool
	hasV bool
}

// Search returns the ranked, diversified hits visible from q.Partition.
func (s *Store) Search(ctx context.Context, q memory.Query) ([]memory.Hit, error) {
	if err := checkScope(q.Agent, q.Partition); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = s.opts.InjectionCap
	}
	cands := map[string]*candidate{}
	if err := s.ftsCandidates(ctx, q, cands); err != nil {
		return nil, err
	}
	// The vector channel embeds the query; a failure here is recorded for
	// Status and leaves an FTS-only result rather than an error.
	var qvec []float32
	if s.embeds() && strings.TrimSpace(q.Text) != "" {
		f := embedFor{trace: q.TraceID, session: q.SessionID, purpose: purposeQuery}
		if vs, err := s.embedTexts(ctx, []string{q.Text}, f); err == nil && len(vs) == 1 {
			qvec = vs[0]
		}
	}
	if len(qvec) > 0 {
		if err := s.vecCandidates(ctx, q, qvec, cands); err != nil {
			return nil, err
		}
	}
	if len(cands) == 0 {
		return nil, nil
	}
	return s.rank(ctx, cands, limit), nil
}

// layerNames is the layer filter of a query, as the statements bind it. No
// layers means every layer, and picks the statement without the filter.
func layerNames(q memory.Query) []string {
	names := make([]string, 0, len(q.Layers))
	for _, l := range q.Layers {
		names = append(names, string(l))
	}
	return names
}

// aboutFilter is the optional filter on who an item is about: nil for none.
func aboutFilter(q memory.Query) *string {
	about := strings.TrimSpace(q.About)
	if about == "" {
		return nil
	}
	return &about
}

// The statements below carry the agent + partition + layer + about filter of
// a query. The partition rule is not optional and there is no statement that
// omits it.

// recentItems lists the most recent items the query can see.
func (s *Store) recentItems(ctx context.Context, q memory.Query) ([]memory.Item, error) {
	layers, about := layerNames(q), aboutFilter(q)
	var out []memory.Item
	if len(layers) == 0 {
		rows, err := s.q().ListRecentItems(ctx, memdb.ListRecentItemsParams{
			Agent: q.Agent, Partition: q.Partition, About: about, K: candidateK,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, fromRow(itemRow(r)))
		}
		return out, nil
	}
	rows, err := s.listRecentItemsInLayers(ctx, q, layers)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// matchItems is the BM25 top-K of an FTS5 MATCH expression, best first.
func (s *Store) matchItems(ctx context.Context, q memory.Query, match string) ([]memdb.MatchItemsRow, error) {
	layers, about := layerNames(q), aboutFilter(q)
	if len(layers) == 0 {
		return s.q().MatchItems(ctx, memdb.MatchItemsParams{
			Match: match, Agent: q.Agent, Partition: q.Partition, About: about, K: candidateK,
		})
	}
	return s.matchItemsInLayers(ctx, q, match, layers)
}

// embeddedItems lists the items the query can see that have a vector of the
// current model.
func (s *Store) embeddedItems(ctx context.Context, q memory.Query) ([]memory.Item, error) {
	layers, about := layerNames(q), aboutFilter(q)
	var out []memory.Item
	if len(layers) == 0 {
		rows, err := s.q().ListEmbeddedItems(ctx, memdb.ListEmbeddedItemsParams{
			Model: s.opts.EmbedModel.ID, Agent: q.Agent, Partition: q.Partition, About: about,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, fromRow(itemRow(r)))
		}
		return out, nil
	}
	rows, err := s.q().ListEmbeddedItemsInLayers(ctx, memdb.ListEmbeddedItemsInLayersParams{
		Model: s.opts.EmbedModel.ID, Agent: q.Agent, Partition: q.Partition, Layers: layers, About: about,
	})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, fromRow(itemRow(r)))
	}
	return out, nil
}

// ftsCandidates fills cands from the BM25 top-K, or from the most recent
// items when the query is empty after sanitising.
func (s *Store) ftsCandidates(ctx context.Context, q memory.Query, cands map[string]*candidate) error {
	match := ftsQuery(q.Text)
	if match == "" {
		items, err := s.recentItems(ctx, q)
		if err != nil {
			return err
		}
		for _, it := range items {
			cands[string(it.ID)] = &candidate{item: it, hasF: true}
		}
		return nil
	}
	rows, err := s.matchItems(ctx, q, match)
	if err != nil {
		return err
	}
	for _, r := range rows {
		it := fromRow(itemRow{
			ID: r.ID, Layer: r.Layer, Text: r.Text, About: r.About, Visibility: r.Visibility,
			Agent: r.Agent, Partition: r.Partition, UserID: r.UserID, Role: r.Role,
			SessionID: r.SessionID, TraceID: r.TraceID, CreatedAt: r.CreatedAt, Tainted: r.Tainted,
		})
		// bm25 is negative; smaller is better
		cands[string(it.ID)] = &candidate{item: it, hasF: true, fts: -r.Score}
	}
	return nil
}

// vecCandidates scores every visible vector of the current model in Go
// (brute-force cosine, no CGO) and keeps the best.
func (s *Store) vecCandidates(ctx context.Context, q memory.Query, qvec []float32, cands map[string]*candidate) error {
	embedded, err := s.embeddedItems(ctx, q)
	if err != nil {
		return err
	}
	items := map[string]memory.Item{}
	var ids []string
	for _, it := range embedded {
		ids = append(ids, string(it.ID))
		items[string(it.ID)] = it
	}
	vecs := s.loadVectors(ctx, ids)
	type scored struct {
		id  string
		sim float64
	}
	all := make([]scored, 0, len(vecs))
	for _, id := range ids {
		if v, ok := vecs[id]; ok {
			all = append(all, scored{id, memory.Cosine(qvec, v)})
		}
	}
	// Deterministic top-K: score first, id as the tie-breaker.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].sim != all[j].sim {
			return all[i].sim > all[j].sim
		}
		return all[i].id < all[j].id
	})
	if len(all) > candidateK {
		all = all[:candidateK]
	}
	for _, sc := range all {
		c, ok := cands[sc.id]
		if !ok {
			c = &candidate{item: items[sc.id]}
			cands[sc.id] = c
		}
		c.vec, c.hasV = sc.sim, true
	}
	return nil
}

// rank normalises both channels, applies the recency decay and runs MMR.
func (s *Store) rank(ctx context.Context, cands map[string]*candidate, limit int) []memory.Hit {
	ids := make([]string, 0, len(cands))
	for id := range cands {
		ids = append(ids, id)
	}
	sort.Strings(ids) // stable input order: the same query twice ranks the same

	ftsRaw := make([]float64, len(ids))
	vecRaw := make([]float64, len(ids))
	hasVectors := false
	for i, id := range ids {
		c := cands[id]
		ftsRaw[i], vecRaw[i] = c.fts, c.vec
		if c.hasV {
			hasVectors = true
		}
	}
	ftsN, vecN := memory.Normalise(ftsRaw), memory.Normalise(vecRaw)

	vecs := s.loadVectors(ctx, ids)
	now := s.now()
	scored := make([]memory.Candidate, 0, len(ids))
	for i, id := range ids {
		c := cands[id]
		f, v := 0.0, 0.0
		if c.hasF {
			f = ftsN[i]
		}
		if c.hasV {
			v = vecN[i]
		}
		half := s.opts.HalfLife
		if c.item.Layer == memory.LayerNote {
			half *= memory.NoteDecaySlowdown
		}
		scored = append(scored, memory.Candidate{
			ID:    id,
			Score: memory.Combine(f, v, hasVectors, memory.Decay(now.Sub(c.item.Prov.Time), half)),
			Vec:   vecs[id],
			Words: memory.Words(c.item.Text),
		})
	}
	picked := memory.MMR(scored, memory.MMRLambda, limit)
	hits := make([]memory.Hit, 0, len(picked))
	for _, p := range picked {
		hits = append(hits, memory.Hit{Item: cands[p.ID].item, Score: p.Score})
	}
	return hits
}
