package pdbcompat

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// ResponseTooLargeType is the RFC 9457 problem-type URI for pre-flight
// budget-exceeded 413 responses. Package constant so the handler wiring
// and the parity tests reference the same literal -- drift between the
// wire value and the documented value is a silent compatibility break.
const ResponseTooLargeType = "https://peeringdb-plus.fly.dev/errors/response-too-large"

// BudgetExceeded describes a request whose estimated response size
// exceeds the configured PDBPLUS_RESPONSE_MEMORY_LIMIT. Populated by
// CheckBudget; consumed by writeBudgetError (413 writer) and
// structured-log emission in the handler + OTel span
// attributes for the memory-budget counter.
//
// Only MaxRows and BudgetBytes are serialized onto the wire;
// EstimatedBytes, Count, Entity, and Depth are internal diagnostics
// carried in the struct so callers can log / trace them without a
// second trip through TypicalRowBytes.
type BudgetExceeded struct {
	MaxRows        int    `json:"max_rows"`
	BudgetBytes    int64  `json:"budget_bytes"`
	EstimatedBytes int64  `json:"-"`
	Count          int    `json:"-"`
	Entity         string `json:"-"`
	Depth          int    `json:"-"`
}

// CheckBudget reports whether a request of `count` rows for `entity` at
// `depth` fits under `budgetBytes`. The BudgetExceeded diagnostics are
// populated on BOTH outcomes so the caller can reuse EstimatedBytes for
// in-flight pool admission without recomputing the count × row-size math
// (a second computation could silently drift from the 413 pricing); ok
// distinguishes fits (true) from over-budget (false).
//
// budgetBytes <= 0 disables the check entirely -- same semantic as
// PDBPLUS_SYNC_MEMORY_LIMIT=0. This is the documented local-dev escape
// hatch and the reason the unbounded limit=0 is safe to expose
// in prod (the budget is the DoS safety net).
//
// The math: perRow = TypicalRowBytes(entity, depth); estimated = count
// × perRow; over budget iff estimated > budgetBytes. The estimate is
// conservative by construction -- TypicalRowBytes is the measured mean
// doubled and rounded up, and count is a precise SELECT COUNT(*)
// against the already-filtered query, so false-positive 413s are rare
// and preferred over OOM.
//
// Overflow: count is an int from SELECT COUNT(*); perRow tops out near
// 10 KiB in the lookup table. count × perRow comfortably fits int64
// until count exceeds ~10^15, which is 10^8× the current PeeringDB
// fleet size. No overflow guard needed in practice.
func CheckBudget(count int, entity string, depth int, budgetBytes int64) (BudgetExceeded, bool) {
	if budgetBytes <= 0 {
		return BudgetExceeded{}, true
	}
	return checkBudgetBytes(count, TypicalRowBytes(entity, depth), entity, depth, budgetBytes)
}

// checkBudgetBytes is CheckBudget with an explicit size per row. It is
// for a response that is not a Registry type (the as_set lookup bills
// asSetEntryBytes for each entry). entity and depth are diagnostics
// only.
func checkBudgetBytes(count, perRow int, entity string, depth int, budgetBytes int64) (BudgetExceeded, bool) {
	if budgetBytes <= 0 {
		return BudgetExceeded{}, true
	}
	if perRow <= 0 {
		// Defensive: TypicalRowBytes returns defaultRowSize (>0) for
		// unknown entities, and asSetEntryBytes is a positive constant,
		// so this branch is unreachable today. Guards against a future
		// change that zeroes a size without also updating this check.
		perRow = defaultRowSize
	}
	estimated := int64(count) * int64(perRow)
	info := BudgetExceeded{
		MaxRows:        int(budgetBytes / int64(perRow)),
		BudgetBytes:    budgetBytes,
		EstimatedBytes: estimated,
		Count:          count,
		Entity:         entity,
		Depth:          depth,
	}
	return info, estimated <= budgetBytes
}

// budgetProblemBody is the exact on-the-wire shape.
// Hand-rolled rather than reusing httperr.ProblemDetail because the
// latter hardcodes Type="about:blank" and lacks the max_rows /
// budget_bytes extension fields. Keeping the custom shape in a local
// struct confines the extension to the pdbcompat surface.
type budgetProblemBody struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Status      int    `json:"status"`
	Detail      string `json:"detail"`
	Instance    string `json:"instance,omitempty"`
	MaxRows     int    `json:"max_rows"`
	BudgetBytes int64  `json:"budget_bytes"`
}

// WriteBudgetProblem writes the RFC 9457 413 response described
// above. writeBudgetError calls it when the request Accept header names
// application/problem+json. Does not set Retry-After: the failure is
// request-shape (wrong filters / too-large page), not transient
// resource pressure; retrying the same request would produce the same
// 413. Operators who want to retrieve more rows must narrow their
// filters or page smaller.
//
// `instance` is written through untouched to the `instance` field of
// the problem-detail body when non-empty; callers typically pass
// r.URL.Path.
func WriteBudgetProblem(w http.ResponseWriter, instance string, info BudgetExceeded) {
	body := budgetProblemBody{
		Type:        ResponseTooLargeType,
		Title:       "Response exceeds memory budget",
		Status:      http.StatusRequestEntityTooLarge,
		Detail:      budgetDetail(info),
		Instance:    instance,
		MaxRows:     info.MaxRows,
		BudgetBytes: info.BudgetBytes,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Powered-By", poweredByHeader)
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_ = json.NewEncoder(w).Encode(body)
}

// budgetDetail is the human-readable text of a 413: the problem+json
// detail and the meta.error of the upstream form.
func budgetDetail(info BudgetExceeded) string {
	return fmt.Sprintf(
		"Request would return ~%d rows totaling ~%d bytes; limit is %d bytes",
		info.Count, info.EstimatedBytes, info.BudgetBytes,
	)
}

// writeBudgetError writes the 413 of a request over the response memory
// budget. The upstream-form body carries max_rows and budget_bytes in
// meta, next to error (meta is where upstream puts truncated and
// pagination). A request that asks for problem+json gets the
// WriteBudgetProblem body.
func writeBudgetError(w http.ResponseWriter, r *http.Request, info BudgetExceeded) {
	writeError(w, r, apiError{
		Status: http.StatusRequestEntityTooLarge,
		Detail: budgetDetail(info),
		Meta: map[string]any{
			"max_rows":     info.MaxRows,
			"budget_bytes": info.BudgetBytes,
		},
		budget: &info,
	})
}
