package store

import (
	"fmt"
	"strings"

	"holaclaw/internal/event"
)

// The statements sqlc cannot check. Everything else is in queries/*.sql.
//
//   - takeDailySQL: sqlc does not see a parameter in the WHERE of an upsert's
//     DO UPDATE, and generates a call with one argument too few.
//   - listTracesSQL and sessionUsageSQL: sqlc does not read inside FILTER
//     (WHERE ...) either, and it types a nullable integer SUM as a float.
//     Both share usageSums, which is built from the Go list of counted event
//     types so the two cannot drift apart.

const takeDailySQL = `INSERT INTO usage_daily (agent, key, day, n) VALUES (?, ?, ?, 1)
	ON CONFLICT (agent, key, day) DO UPDATE SET n = n + 1 WHERE n < ?`

var listTracesSQL = `
	SELECT trace_id, MIN(time), MAX(time), COUNT(*),
	       COUNT(*) FILTER (WHERE type = ?), ` + usageSums + `,
	       (SELECT type FROM events AS last
	         WHERE last.session_id = e.session_id AND last.trace_id = e.trace_id
	         ORDER BY last.id DESC LIMIT 1)
	  FROM events AS e
	 WHERE e.session_id = ?
	 GROUP BY trace_id
	 ORDER BY MIN(time) DESC, trace_id DESC`

// sessionUsageSQL totals n given sessions, or every session when n is 0.
func sessionUsageSQL(n int) string {
	q := `SELECT session_id, ` + usageSums + ` FROM events WHERE session_id <> ''`
	if n > 0 {
		q += ` AND session_id IN (?` + strings.Repeat(", ?", n-1) + `)`
	}
	return q + ` GROUP BY session_id`
}

// usageSums is event.UsageOf summed in SQL: six aggregate columns — prompt
// tokens, completion tokens, cost, cached tokens, reasoning tokens, unpriced
// calls — over the rows of the group whose type is in event.UsageTypes, in
// the order usageDest scans them. The tokens are TOTALs (zero when none);
// cost and the details are SUMs, NULL when no event reported one, so "not
// reported" survives the sum. A completion count missing from an event falls
// back to the browser's old output_tokens name, a missing cost_nanousd to the
// old float cost; a value that is not a JSON number, and an attrs object that
// is not JSON, count as not reported rather than failing the query, as they
// do in Go. The type list is built from the
// Go one, so the two cannot name different events; a test holds the sums to
// the Go helper on the same events.
var usageSums = func() string {
	names := make([]string, 0, len(event.UsageTypes))
	for _, t := range event.UsageTypes {
		// Our own constants, never input: quoted here rather than bound, so
		// the fragment can sit in any query without shifting its arguments.
		names = append(names, "'"+strings.ReplaceAll(string(t), "'", "''")+"'")
	}
	counted := "type IN (" + strings.Join(names, ", ") + ")"
	// typed is the attribute when its JSON type is one of types, NULL
	// otherwise; num is any number. The CASEs nest because json_type fails on
	// an attrs object that is not JSON.
	typed := func(name, types string) string {
		return "(CASE WHEN json_valid(attrs) THEN CASE WHEN json_type(attrs, '$." + name +
			"') IN (" + types + ") THEN json_extract(attrs, '$." + name + "') END END)"
	}
	num := func(name string) string { return typed(name, "'integer', 'real'") }
	// cost is in nano-USD and an integer, so its SUM is exact: cost_nanousd,
	// else the legacy USD float rounded to the nano-USD (event.UsageOf).
	legacy := num(event.AttrLegacyCost)
	cost := "COALESCE(" + typed(event.AttrCostNanoUSD, "'integer'") +
		", CASE WHEN " + legacy + " >= 0 THEN CAST(ROUND(" + legacy + " * 1e9) AS INTEGER) END)"
	prompt, unpriced := num(event.AttrPromptTokens), num(event.AttrUnpricedCalls)
	return fmt.Sprintf(`CAST(TOTAL(%s) FILTER (WHERE %s) AS INTEGER),
		       CAST(TOTAL(COALESCE(%s, %s)) FILTER (WHERE %s) AS INTEGER),
		       SUM(%s) FILTER (WHERE %s),
		       CAST(SUM(%s) FILTER (WHERE %s) AS INTEGER),
		       CAST(SUM(%s) FILTER (WHERE %s) AS INTEGER),
		       CAST(TOTAL(CASE WHEN %s IS NOT NULL THEN %s
		                       WHEN %s IS NOT NULL AND %s IS NULL THEN 1 ELSE 0 END) FILTER (WHERE %s) AS INTEGER)`,
		prompt, counted,
		num(event.AttrCompletionTokens), num(event.AttrOutputTokens), counted,
		cost, counted,
		num(event.AttrCachedTokens), counted,
		num(event.AttrReasoningTokens), counted,
		unpriced, unpriced, prompt, cost, counted)
}()

// usageDest is where a row scans the usageSums columns into u.
func usageDest(u *event.Usage) []any {
	return []any{&u.PromptTokens, &u.CompletionTokens, &u.Cost, &u.CachedTokens, &u.ReasoningTokens, &u.UnpricedCalls}
}
