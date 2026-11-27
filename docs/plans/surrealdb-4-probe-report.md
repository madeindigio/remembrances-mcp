# SurrealDB 4 probe report (Stream A, phases A0 to A2)

- Date: 2026-11-27. Branch: `feat/surrealdb-4`.
- Engines:
  - embedded 3.2.4, which is the wrapper library this branch still links;
  - remote `surrealdb/surrealdb:v3.3.5`;
  - remote `surrealdb/surrealdb:v4.0.1`.
- Remote client: `surrealdb.go/v2` v2.0.1. It negotiated plain `cbor` with 3.3.5 and
  `cbor.2` with 4.0.1.
- Command:
  `go run -tags surrealprobe ./cmd/surrealql-probe [-url ws://host:port -user root -pass root]`

## Verdict

**The tenancy clauses behave the same on 3.3.5 and 4.0.1.** No data-isolation
difference was found, so A1 and A2 went ahead.

All hard assertions pass on all three engines:

- 595 OK.
- 5 ERR. These are the expected rejections: prefix FLEXIBLE, an unknown field on a
  SCHEMAFULL table, MTREE, HNSW DEFER and SEARCH ANALYZER.
- `0 statements were rejected by the engine.`

The differences listed further down are in constructs the storage layer used outside
the tenancy clauses. A2 fixed them, or they are left for A3.

## Tenancy clauses (hard assertions)

These clauses are rendered by `internal/storage` itself, through `storage.RenderTenancy`
and `storage.LegacyPrincipalStatement`, which build only with the `surrealprobe` tag:

```
where:         WHERE org_id = type::record($__org) AND scope IN $__scopes.map(|$s| type::record($s)) AND valid_to = NONE AND ...
whereAny:      WHERE org_id = type::record($__org) AND scope IN $__scopes.map(|$s| type::record($s)) AND ...
contentFields: org_id: type::record($__org), scope: type::record($__scope), valid_from: time::now(), updated_at: time::now(), version: sequence::nextval('mem_version'), created_by: type::record($__user),
updateSet:     updated_at = time::now(), version = sequence::nextval('mem_version'),
invalidateSet: valid_to = time::now(), updated_at = time::now(), version = sequence::nextval('mem_version')
params:        __org, __scope, __scopes, __user
```

Every case below returns the same row count on 3.2.4 (embedded), 3.3.5 and 4.0.1.
Verdict: same on all three.

| Statement | Rows |
|---|---|
| contentFields writes: alice a1 (x2), amy a2, bob b1, digit-keyed `org:42`, legacy `john-doe` | 1 each |
| Legacy materialisation transaction (four `UPSERT type::record(...)`) | runs; scope and org link exist (1, 1) |
| invalidateSet by bob, and by sibling scope amy, on alice's row | 0, 0 |
| updateSet by bob, and by a forged cross-org grant, on another org's row | 0, 0 |
| Own invalidate and own edit; org_id and scope unchanged afterwards | 1, 1, 1 |
| where: alice / amy / nosy (a2 plus granted a1) / bob | 1 / 1 / 2 / 1 |
| whereAny: alice (with tombstone) / nosy / bob over org a rows | 2 / 3 / 0 |
| where: forged grant of `mem_scope:b1` held by org a | 0 |
| where: digit-keyed principal own row; alice over it | 1; 0 |
| where: legacy principal own row; over org a rows | 1; 0 |
| where with an empty `$__scopes` | 0 |
| Feed shape (whereAny, `version > $since`, ORDER BY version) | 2 |
| Distinct versions over all writes | 6 |

The RM-2, RM-3 and RM-9 runtime shapes (15 cases) and every migration statement from
v1 to v14 are also the same on all three engines.

Principal ids are restricted to `[A-Za-z0-9_]` keys by `principal.Validate`, so the
one-argument `type::record` in the tenancy clauses never receives a hyphenated or
non-id string. That is why it is unaffected by the 4.0 change below.

## Observations (3.3.5 vs 4.0.1, remote)

The table lists only the observations that differ between the two servers. The full
output has 52 OBS lines. Everything not listed is the same on both servers:

- `type::record` on a plain name errors on both.
- A name with a colon parses as `Acme:Corp` on both.
- Two-argument `type::record` and `table:⟨key⟩` round-trip on both.
- RELATE and UPSERT behave the same, including `UPSERT ... WHERE` creating exactly one
  row.
- `option<datetime>` refuses NULL on both. A zero `time.Time` is sent as NONE and
  accepted.
- `time.Duration` is sent as a duration.
- Protected `LET` names are refused on both.
- Brute-force `<|k,COSINE|>` works without an index.

| Statement | 3.3.5 | 4.0.1 | Verdict |
|---|---|---|---|
| `type::record('x:john-doe')` | `x:john`, silently truncated | ERR could not cast | Fixed (A2): `type::record('<table>', $key)` after a Go-side check |
| `(id = type::record($e) OR name = $e)`, `$e='risky_ent:john-doe'` | 0 rows | ERR | Fixed (A2): `entityLookup` |
| BM25 `search::score(1)`, "quick fox" over 4 docs | 0, 0, 0 | 0.94, 0.65, 0.56; order changes 1,2,3 to 2,1,3 | Left for A3 |
| Events hybrid `score*0.5 + cos*0.5` | 0.5, 0.35, 0 | 0.82, 0.63, 0.47 | Left for A3 |
| Single-term BM25 ("fox") | 0, 0, 0 | 0.47, 0.32, 0.28 | Left for A3 |
| `INFO FOR DB` keys | 12 | 14: adds `compatibility`, `extensions`, `types`; drops `modules` | Fine, because only `tables` is read |
| `INFO FOR TABLE` keys | 5 | 6: adds `migrations` | Fine |
| `RETURN` inside BEGIN..COMMIT, then count rows | 1, so the txn ended | 2, so the txn continued | Fine, because no storage code returns early in a transaction |
| KNN `<|2,150|>` on a field without HNSW | 0 rows, silently | ERR, needs an HNSW or DiskANN index | Fixed (A2): `knnCondition` |
| `DEFINE TABLE t SCHEMAFULL SCHEMAFULL` | OK | Parse error | Fine, because no migration repeats a clause (v1 to v14 pass) |
| Decoded `1.5` into `any` | float32 | float64 | Fixed (A1): one normaliser at the query boundary |

These observations need no change, and are left as found:

- Embedded 3.2.4 returns record ids, datetimes and numbers as JSON strings and float64.
- Embedded 3.2.4 cannot bind a Go `time.Time` to a `datetime` field (it arrives as a
  string). The code already sends dates as RFC 3339 text cast with `<datetime>`.
- `SELECT` without ORDER BY returned id order on both servers in this small sample. 4.0
  does not promise it, so A2 added ORDER BY where a caller depends on the order.

## Found outside the probe

These came out of the integration suite:

- **4.0 compatibility level 4.** A fresh 4.x datastore refuses
  `DEFINE FIELD OVERWRITE source ON kv_memories TYPE object ... DEFAULT {}` on a
  SCHEMAFULL table that has rows. The error is "add MIGRATE EXISTING ROWS". The grammar
  is `MIGRATE EXISTING ROWS AS <name> USING <expr> [FALLBACK <v>]`, and 3.3 cannot parse
  it. It affects v13 run over existing rows on a level-4 database, which is the
  migrate-v4 import path. `TestV13BackfillAttributesLegacyRows` is skipped at level 4.
  This is an open item for A3 and A5.
- `array::distinct(<scalar>)` without GROUP ALL errors on every engine once one row
  matches. Fixed in ListUserIDs, ListFactKeys, ListEntityIDs and ListDocumentPaths.
- With SDK v1.6, the remote path lost record ids, so TraverseGraph and the v13 backfill
  failed even on 3.3.5. Fixed by the v2 normaliser.

## BM25 notes for A3

- `surrealdb_events.go` uses these weights and thresholds:
  - hybrid relevance `search::score(1) * 0.5 + cosine * 0.5`;
  - candidate filter `content @1@ $q OR cosine > 0.3`;
  - text-only relevance `search::score(1)`.
- On 3.x, BM25 weighs a term found in half or more of the documents at zero. On small
  or uniform sets, the hybrid was therefore close to `0.5 * cosine`.
- On 4.0, BM25 contributes 0.3 to 0.9 per match, so text matches now outrank
  vector-only matches. The text-only order changed in the probe.
- The fixed `0.3` cosine threshold is unaffected. Any score threshold added later must
  be re-tuned.
- `REBUILD INDEX` was not run, as A3 asks.
