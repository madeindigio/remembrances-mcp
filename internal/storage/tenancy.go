package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/madeindigio/remembrances-mcp/v2/internal/principalmark"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// The tenancy layer (RM-2 and RM-3).
//
// Every statement the storage layer emits carries the same two clauses:
//
//	reads:  org_id = type::record($__org) AND scope one of $__scopes
//	writes: org_id: type::record($__org), scope: type::record($__scope), ...
//
// They are built here rather than spelled out per query so that a new query
// cannot quietly omit them, and so the exact SurrealQL is validated in one
// place. The shapes below were checked against the linked SurrealDB 3.x engine
// with `go run -tags surrealprobe ./cmd/surrealql-probe rm239`; in particular a
// record link compared to a plain string parameter parses and matches nothing,
// which is why every id goes through type::record().
//
// Two rules are absolute:
//
//   - No principal, deny. A missing principal is an error, never an unfiltered
//     query. See requirePrincipal below for the one deliberate exception, the
//     single-user local path.
//   - An empty visible scope set selects nothing, never everything.

// Parameter names the tenancy clauses bind. They are prefixed so they cannot
// collide with a query's own parameters.
const (
	paramOrg    = "__org"
	paramScopes = "__scopes"
	paramScope  = "__scope"
	paramUser   = "__user"
)

// maxScopeBranches is the largest number of read scopes whereByScope renders as
// one index range each.
const maxScopeBranches = 32

// readWhere renders the WHERE clause that selects the rows of the caller's org
// that live in one of its n read scopes, have not been invalidated (live) and
// meet the conditions. The scope ids stay in $__scopes; only their number
// shapes the text.
//
// The text decides which index the engine uses (SurrealDB 4.0, EXPLAIN):
//
//   - `[ids] CONTAINS scope` is never served by an index, so the engine is free
//     to use the one of the query's own condition: a record id, a name, a date,
//     a KNN or full-text operator, or the version order of the change feed.
//     `scope = id` and `scope IN [id]` are not neutral: they draw the engine to
//     (org_id, scope, valid_to), and reading one event by its id then reads
//     every event of the scope;
//   - byScope renders one branch per scope, joined with OR: a union of exact
//     index ranges, from which the engine counts without reading the rows. It
//     is for reads that only the scope narrows.
func readWhere(n int, live, byScope bool, conditions ...string) string {
	id := func(i int) string { return fmt.Sprintf("type::record($%s[%d])", paramScopes, i) }
	render := func(scope string) string {
		parts := []string{"org_id = type::record($" + paramOrg + ")", scope}
		if live {
			parts = append(parts, "valid_to = NONE")
		}
		for _, c := range conditions {
			if c = strings.TrimSpace(c); c != "" {
				parts = append(parts, c)
			}
		}
		return strings.Join(parts, " AND ")
	}
	if !byScope || n == 0 || n > maxScopeBranches {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = id(i)
		}
		return "WHERE " + render("["+strings.Join(ids, ", ")+"] CONTAINS scope")
	}
	branches := make([]string, 0, n)
	for i := 0; i < n; i++ {
		branches = append(branches, "("+render("scope = "+id(i))+")")
	}
	return "WHERE (" + strings.Join(branches, " OR ") + ")"
}

// knnEF is the search-time ef parameter of the HNSW KNN operator. SurrealDB
// 3.x removed the bare `<|k|>` spelling with the M-Tree it belonged to: the
// operator now needs either an ef (HNSW) or a distance (brute force). It is
// pinned rather than left to the engine default for the same reason the index
// build parameters are, and matches the EFC the indexes are built with.
const knnEF = 150

// knnCondition renders the HNSW KNN predicate on table.field against $param,
// for searches whose only other conditions are the tenancy and valid_to
// equalities (search_vectors, search_documents).
//
// The HNSW spelling `<|k,ef|>` is used only on a field migrations.VectorIndexes
// declares an index for: SurrealDB 4 refuses it on a field without an HNSW
// index ("needs an HNSW or DiskANN index"). Any other field gets the exact
// form. With the tenancy and valid_to conditions alone, HNSW returned exactly
// k rows in exact order on embedded and remote 4.0.1, including when hundreds
// of nearer rows were unreadable or invalidated
// (knn_limit_integration_test.go pins it); searches with selective extra
// conditions use exactKNNCondition instead (see below).
func knnCondition(table, field, param string, k int) string {
	for _, vi := range migrations.VectorIndexes {
		if vi.Table == table && vi.Field == field {
			return fmt.Sprintf("%s <|%d,%d|> $%s", field, k, knnEF, param)
		}
	}
	return exactKNNCondition(field, param, k)
}

// knnConditionK is knnCondition for a read that over-fetches: the HNSW ef
// is at least k, so a k above knnEF still searches k candidates.
func knnConditionK(table, field, param string, k int) string {
	for _, vi := range migrations.VectorIndexes {
		if vi.Table == table && vi.Field == field {
			ef := knnEF
			if k > ef {
				ef = k
			}
			return fmt.Sprintf("%s <|%d,%d|> $%s", field, k, ef, param)
		}
	}
	return exactKNNCondition(field, param, k)
}

// exactKNNCondition renders the vector predicate on field against $param: the
// exact brute-force operator `<|k,COSINE|>`, not the HNSW `<|k,ef|>`.
//
// Every vector read combines the predicate with other conditions (tenancy and
// valid_to always; tags, path, dates and status in SearchKBDocuments), and on
// SurrealDB 4.0.1 the HNSW operator filters inside its candidate list, so a
// selective condition starves it and the query returns fewer than k rows.
// Probed with 3000 chunk rows of which 5 carry a given tag (embedded unless
// noted):
//
//   - `embedding <|3,150|> $q AND tag_index CONTAINSANY [...]` returned the
//     three tagged rows, but the same conditions in the other order returned
//     one, and with an index on tag_index the planner served the tag index
//     and returned one;
//   - `<|3,150|>` with a `string::starts_with(...)` condition matched by
//     hundreds of rows returned two;
//   - `<|k,COSINE|>` with the same conditions returned exactly k rows, the
//     same set as a full `ORDER BY similarity` scan, in every order, on the
//     embedded engine and on a remote server;
//   - on that (deliberately tie-heavy) data set the unfiltered `<|5,150|>`
//     returned rows of similarity 0 while rows of 0.89 existed, embedded
//     and remote.
//
// The brute-force operator applies the conditions first. search_vectors and
// search_documents, whose only conditions are the tenancy and valid_to
// equalities, did not show the starvation and keep HNSW (knnCondition). The cost is a cosine per live row of the caller's scopes
// (about 10 to 60 ms per 3000 rows in the probe); a store with very many rows
// would want an HNSW path for unfiltered queries. Both majors run the
// operator with or without an index.
func exactKNNCondition(field, param string, k int) string {
	return fmt.Sprintf("%s <|%d,COSINE|> $%s", field, k, param)
}

// changeFeedSequence is the org-wide monotonic counter every write draws its
// `version` from. A per-row counter would make (org_id, version) useless as a
// feed order; a shared sequence makes it a total order and turns
// idx_<prefix>_org_version into the range scan RM-9 asks for.
const changeFeedSequence = "mem_version"

// versionExpr is the SurrealQL that allocates the next version.
const versionExpr = "sequence::nextval('" + changeFeedSequence + "')"

// requirePrincipal is the fail-closed switch of RM-2. When it is set, a
// storage call whose context carries no principal returns ErrNoPrincipal
// instead of falling back to the synthetic local principal.
//
// It is a package-level setting rather than a field so that it applies to
// every storage implementation in the process, including the wrappers modules
// install; the same reasoning as SetEmbeddingDimension.
var requirePrincipal atomic.Bool

// SetRequirePrincipal turns the legacy no-principal path on or off.
//
// The end state (RM-10) is that v1 builds ship with it on and the legacy path
// is removed. It defaults to off in this release so that stdio mode, where
// Remembrances runs single-user inside the agent and no token exists, keeps
// working: those calls run as LocalPrincipal, which is a real principal in the
// legacy org rather than an absence of one. Isolation is enforced either way;
// this flag only decides whether the fallback identity may be used at all.
func SetRequirePrincipal(v bool) { requirePrincipal.Store(v) }

// RequirePrincipal reports whether the legacy no-principal path is disabled.
func RequirePrincipal() bool { return requirePrincipal.Load() }

// LegacyLineEndOfSupport is the date the pre-principal line stops working
// (RM-10). It is the date the README's end-of-support section and the CHANGELOG
// deprecation entry name, declared once here so the running binary and the two
// documents cannot drift apart.
const LegacyLineEndOfSupport = "15 December 2026"

// LegacyLineNotice returns the end-of-support warning an operator should see at
// startup, or the empty string when the deployment is already on the supported
// line.
//
// A notice that lives only in a README reaches the people who read READMEs. The
// deployments this one is for are the others: they run with the legacy fallback
// enabled, they stop working on the date above, and their operator finds out
// either at startup or on the day. Callers log whatever this returns; the
// emptiness of it is the whole condition, so a deployment that has already
// migrated is never nagged.
func LegacyLineNotice() string {
	if RequirePrincipal() {
		return ""
	}
	return "the pre-principal legacy path is enabled and loses support on " + LegacyLineEndOfSupport +
		"; set --require-principal (GOMEM_REQUIRE_PRINCIPAL=true) once every caller supplies an identity, " +
		`and see the README section "End of support for the legacy line" for the migration path`
}

// ErrNoPrincipal is re-exported so storage callers need not import the
// principal package just to test for the fail-closed error.
var ErrNoPrincipal = principal.ErrNoPrincipal

// LocalUserID is the legacy user_id the synthetic local principal stands for.
// It matches the label the single-user stdio path has always written.
const LocalUserID = "local"

var (
	localPrincipalOnce sync.Once
	localPrincipal     *principal.Principal
)

// LocalPrincipal returns the synthetic principal for the single-user local
// path. It resolves to exactly the records the v13 backfill created for a
// legacy instance, so a datastore migrated from v12 keeps serving its own rows
// to the local user rather than looking empty.
func LocalPrincipal() *principal.Principal {
	localPrincipalOnce.Do(func() {
		slug := migrations.Slug(LocalUserID)
		localPrincipal = &principal.Principal{
			Org:          migrations.LegacyOrgID,
			User:         "app_user:legacy_" + slug,
			WriteScope:   "mem_scope:legacy_personal_" + slug,
			Scopes:       []string{migrations.LegacyUnassignedScopeID},
			LegacyUserID: LocalUserID,
		}
		principalmark.MarkLegacy(localPrincipal)
	})
	return localPrincipal.Clone()
}

// PrincipalForUser builds the legacy principal for a caller-supplied user_id.
//
// It exists for the transition only: the pre-v13 API is "pass me a user label
// and I will treat it as the owner", and until every caller carries a real
// principal that label has to map onto the records the v13 backfill derived
// from it. Once require_principal is on everywhere (RM-10) this function and
// its callers go away together.
func PrincipalForUser(userID string) *principal.Principal {
	if strings.TrimSpace(userID) == "" {
		return LocalPrincipal()
	}
	slug := migrations.Slug(userID)
	p := &principal.Principal{
		Org:          migrations.LegacyOrgID,
		User:         "app_user:legacy_" + slug,
		WriteScope:   "mem_scope:legacy_personal_" + slug,
		Scopes:       []string{migrations.LegacyUnassignedScopeID},
		LegacyUserID: userID,
	}
	principalmark.MarkLegacy(p)
	return p
}

// tenancy is the resolved tenant context of one storage call: the principal
// plus the parameters its clauses bind. Building it is the first thing every
// storage method does, and its error is returned unchanged, so "no principal"
// surfaces as a failure of the call rather than as an empty result.
type tenancy struct {
	p *principal.Principal
}

// scope resolves the tenancy for a call.
//
// Order of resolution:
//  1. a principal in the context, which is the only path once RM-10 lands;
//  2. otherwise, if the legacy path is enabled, the principal derived from the
//     caller-supplied legacy user id (empty means the local user);
//  3. otherwise ErrNoPrincipal.
//
// legacyUserID is the userID parameter the pre-RM-2 signatures still carry. It
// is consulted only in case 2: when the context has a principal, the parameter
// is ignored outright, which is what "demoted to legacy" means.
func (s *SurrealDBStorage) scope(ctx context.Context, legacyUserID string) (*tenancy, error) {
	if p, ok := principal.FromContext(ctx); ok {
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("invalid principal: %w", err)
		}
		return &tenancy{p: p}, nil
	}
	if RequirePrincipal() {
		return nil, fmt.Errorf("%w: require_principal is on and this call carries no identity", ErrNoPrincipal)
	}
	p := PrincipalForUser(legacyUserID)
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("invalid legacy principal for %q: %w", legacyUserID, err)
	}
	s.ensureLegacyPrincipal(ctx, p)
	return &tenancy{p: p}, nil
}

// ensureLegacyPrincipal creates the org, app_user and mem_scope records a
// derived legacy principal points at, once per process per label.
//
// The v13 backfill created these for every user_id that existed when the
// migration ran; a label that appears afterwards has none, and while
// SurrealDB is happy to store a link to a record that does not exist, an ACL
// resolver reading mem_scope would then find nothing to resolve. Failures are
// logged rather than returned: the write path works either way, and refusing
// to serve a read because a convenience row could not be created would be the
// wrong trade.
func (s *SurrealDBStorage) ensureLegacyPrincipal(ctx context.Context, p *principal.Principal) {
	if _, done := s.legacyPrincipals.Load(p.WriteScope); done {
		return
	}

	stmt, params := legacyPrincipalStatement(p)
	if _, err := s.query(ctx, stmt, params); err != nil {
		slog.Debug("could not materialise the legacy principal", "principal", p.String(), "error", err)
		return
	}
	s.legacyPrincipals.Store(p.WriteScope, struct{}{})
}

// legacyPrincipalStmt materialises the records a derived legacy principal
// points at. It is a package-level constant, rather than inline in
// ensureLegacyPrincipal, so the dialect probe executes exactly this text.
const legacyPrincipalStmt = `
BEGIN TRANSACTION;
UPSERT type::record($org) SET name = 'legacy', status = 'active';
UPSERT type::record($scope_all) SET org = type::record($org), kind = 'org', label = 'legacy/unassigned';
UPSERT type::record($user) SET org = type::record($org), subject = $label, display_name = $label, active = true, is_org_admin = false;
UPSERT type::record($scope) SET org = type::record($org), kind = 'personal', owner_user = type::record($user), label = 'legacy/personal/' + $label;
COMMIT TRANSACTION;`

// legacyPrincipalStatement returns legacyPrincipalStmt and the parameters it
// binds for p.
func legacyPrincipalStatement(p *principal.Principal) (string, map[string]interface{}) {
	return legacyPrincipalStmt, map[string]interface{}{
		"org":       p.Org,
		"scope_all": migrations.LegacyUnassignedScopeID,
		"user":      p.User,
		"scope":     p.WriteScope,
		"label":     p.LegacyUserID,
	}
}

// Principal returns the identity this call runs as.
func (t *tenancy) Principal() *principal.Principal { return t.p }

// params merges the tenancy parameters into a query's own parameters. The
// argument may be nil; the returned map is always non-nil and is never the
// argument itself, so a caller can build parameters once and scope them twice.
func (t *tenancy) params(own map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(own)+4)
	for k, v := range own {
		out[k] = v
	}
	out[paramOrg] = t.p.Org
	out[paramScopes] = t.p.ReadScopes()
	out[paramScope] = t.p.WriteScope
	if t.p.User != "" {
		out[paramUser] = t.p.User
	}
	return out
}

// where renders a WHERE clause that is scoped and, unless includeInvalidated
// is set, restricted to live rows. Additional conditions are ANDed after the
// tenant clauses so the index-serving prefix comes first.
func (t *tenancy) where(conditions ...string) string {
	return readWhere(len(t.p.ReadScopes()), true, false, conditions...)
}

// whereByScope is where for a read that no index but the scope's narrows: all
// the live rows, their count, or a field indexed only together with the scope.
// A condition with an index of its own is much slower here; see readWhere.
func (t *tenancy) whereByScope(conditions ...string) string {
	return readWhere(len(t.p.ReadScopes()), true, true, conditions...)
}

// whereByScopeInVersionOrder is whereByScope for a query with ORDER BY version.
// For one scope the engine would take that order from (org_id, version) and
// walk the whole organisation; repeating the branch, which selects the same
// rows once, keeps it on the scope.
func (t *tenancy) whereByScopeInVersionOrder(conditions ...string) string {
	where := t.whereByScope(conditions...)
	if len(t.p.ReadScopes()) != 1 {
		return where
	}
	branch := strings.TrimSuffix(strings.TrimPrefix(where, "WHERE ("), ")")
	return "WHERE (" + branch + " OR " + branch + ")"
}

// writable renders the condition that a row is in the caller's write scope.
// Being able to read a scope does not allow replacing or deleting what others
// keep in it.
//
// A legacy principal also changes the rows the v13 backfill could not assign
// to anybody. They are its own rows from before scopes existed, and it writes
// to no other scope that could hold them.
func (t *tenancy) writable() string {
	condition := "scope = type::record($" + paramScope + ")"
	if t.p.FromLegacyPath() {
		condition = "(" + condition + " OR scope = " + migrations.LegacyUnassignedScopeID + ")"
	}
	return condition
}

// canWrite is writable for a scope id already read from a row.
func (t *tenancy) canWrite(scope string) bool {
	return scope == t.p.WriteScope || (t.p.FromLegacyPath() && scope == migrations.LegacyUnassignedScopeID)
}

// whereWritable is where for the rows a mutation may change.
func (t *tenancy) whereWritable(conditions ...string) string {
	return t.where(append([]string{t.writable()}, conditions...)...)
}

// whereAnyWritable is whereWritable without the valid_to restriction, for the
// code index, which deletes rows instead of invalidating them.
func (t *tenancy) whereAnyWritable(conditions ...string) string {
	return t.whereAny(append([]string{t.writable()}, conditions...)...)
}

// ErrReadOnlyScope is returned by an update or a delete of something the
// caller can read but not change.
var ErrReadOnlyScope = errors.New("storage: this is in a scope the caller can read but not write")

// requireWritable refuses a mutation whose target exists only in scopes the
// caller can read. A target the caller cannot see is not an error here, so the
// answer never tells whether one exists. It explains a refusal; what keeps the
// other scopes untouched is whereWritable in the mutation itself.
func (s *SurrealDBStorage) requireWritable(ctx context.Context, t *tenancy, table, condition string, own map[string]interface{}) error {
	result, err := s.query(ctx, fmt.Sprintf("SELECT %s AS writable FROM %s %s", t.writable(), table, t.where(condition)), t.params(own))
	if err != nil {
		return fmt.Errorf("failed to check the write scope: %w", err)
	}
	if result == nil || len(*result) == 0 || len((*result)[0].Result) == 0 {
		return nil
	}
	for _, row := range (*result)[0].Result {
		if ok, _ := row["writable"].(bool); ok {
			return nil
		}
	}
	return ErrReadOnlyScope
}

// whereAny is where without the valid_to restriction, for the few callers that
// must see invalidated rows: the change feed and the dedup paths.
func (t *tenancy) whereAny(conditions ...string) string {
	return readWhere(len(t.p.ReadScopes()), false, false, conditions...)
}

// contentFields renders the tenant columns for a CREATE ... CONTENT { } or an
// INSERT INTO ... { } body, with a trailing comma so it can be prepended to
// the row's own fields. Every write stamps org, scope, creator, validity start
// and a fresh feed version: a row without them is refused by the schema after
// v13, which is the fail-closed property at the database level.
func (t *tenancy) contentFields() string {
	creator := ""
	if t.p.User != "" {
		creator = t.userExpr()
	}
	return t.contentFieldsCreatedBy(creator)
}

// contentFieldsCreatedBy is contentFields with created_by set to the given
// SurrealQL expression, or left out when it is empty. It exists for writes
// that replace a row and keep the creator of the first version (kb_doc).
func (t *tenancy) contentFieldsCreatedBy(creatorExpr string) string {
	parts := []string{
		"org_id: type::record($" + paramOrg + ")",
		"scope: type::record($" + paramScope + ")",
		"valid_from: time::now()",
		"updated_at: time::now()",
		"version: " + versionExpr,
	}
	if creatorExpr != "" {
		parts = append(parts, "created_by: "+creatorExpr)
	}
	return strings.Join(parts, ",\n\t\t\t") + ",\n\t\t\t"
}

// userExpr renders the principal's user as a record link, or NONE when the
// principal carries no user.
func (t *tenancy) userExpr() string {
	if t.p.User == "" {
		return "NONE"
	}
	return "type::record($" + paramUser + ")"
}

// updateSet renders the tenant columns for an UPDATE ... SET, with a trailing
// comma. It bumps the version and the timestamp but never rewrites org_id,
// scope or created_by: an update must not be able to move a row into another
// tenant.
func (t *tenancy) updateSet() string {
	return "updated_at = time::now(),\n\t\t\tversion = " + versionExpr + ",\n\t\t\t"
}

// invalidateSet renders the SET clause of a soft delete: the row stays, gains
// a valid_to and a new feed version, and so becomes the tombstone RM-9's
// consumers mirror.
func (t *tenancy) invalidateSet() string {
	return "valid_to = time::now(), updated_at = time::now(), version = " + versionExpr
}
