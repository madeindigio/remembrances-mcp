//go:build surrealprobe

package storage

import "github.com/madeindigio/remembrances-mcp/v2/pkg/principal"

// This file exists for cmd/surrealql-probe only, behind the same build tag, so
// none of it reaches a release build. It exposes the tenancy clauses exactly
// as the storage layer renders them: the probe must execute the real output of
// where, whereAny, params and friends, not a hand copy that can drift.

// TenancyRender is the SurrealQL the tenancy layer emits for one principal.
type TenancyRender struct {
	// Where is t.where(conditions...): scoped and live rows only.
	Where string
	// WhereAny is t.whereAny(conditions...): scoped, tombstones included.
	WhereAny string
	// ContentFields is the CREATE ... CONTENT prefix, trailing comma included.
	ContentFields string
	// UpdateSet is the UPDATE ... SET prefix, trailing comma included.
	UpdateSet string
	// InvalidateSet is the soft-delete SET clause.
	InvalidateSet string
	// Params is t.params(own).
	Params map[string]interface{}
}

// RenderTenancy renders every tenancy clause for p, ANDing conditions after
// the tenant predicates and merging own into the parameters.
func RenderTenancy(p *principal.Principal, own map[string]interface{}, conditions ...string) TenancyRender {
	t := &tenancy{p: p}
	return TenancyRender{
		Where:         t.where(conditions...),
		WhereAny:      t.whereAny(conditions...),
		ContentFields: t.contentFields(),
		UpdateSet:     t.updateSet(),
		InvalidateSet: t.invalidateSet(),
		Params:        t.params(own),
	}
}

// LegacyPrincipalStatement is the statement ensureLegacyPrincipal runs for p,
// with its parameters.
func LegacyPrincipalStatement(p *principal.Principal) (string, map[string]interface{}) {
	return legacyPrincipalStatement(p)
}

// ChangeFeedSequence is the sequence every tenancy write draws its version
// from; the probe defines it before exercising contentFields.
const ChangeFeedSequence = changeFeedSequence

// KNNEF is the ef the storage layer passes to the HNSW KNN operator.
const KNNEF = knnEF
