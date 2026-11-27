# ADR: SurrealDB 4 support and the 3.x line

- Status: Proposed (2026-11-27). Accepted when the feat/surrealdb-4 branch passes the
  full 3.x and 4.x integration matrix and the product owner signs it off.
- Suite tracking: ALCH-EP-0010. Suite copy: suite ADR 020,
  `docs/development/decisions/020-surrealdb-4-support-and-the-3x-line.md`.
- Related: Decision 001 (migrate-v3 shells out to the upstream `surreal` binary),
  ADR 004 (pkg/storage alias package), ADR 006 (service principals).

## Context

SurrealDB 4.0.0 went GA on 2026-11-03. The latest release is 4.0.1 (2026-11-09).
Remembrances reaches SurrealDB in two ways:

1. **External server**, through `github.com/surrealdb/surrealdb.go` v1.6.0.
2. **Embedded**, through the C ABI of the Rust wrapper `surrealdb-embedded`, which
   Remembrances loads with purego/dlopen. It does not import the wrapper's Go package.
   Remembrances builds today link the `surrealdb` crate 3.2.4 from the wrapper's
   `surrealdb-3x` branch, with the kv-mem, kv-rocksdb and kv-surrealkv engines. The
   wrapper's `main` branch is on 2.3.10.

These facts drive the decision:

- **The Go SDK v1.x cannot talk to a 4.0 server.** 4.0 refuses its CBOR tags 9 and 13.
  `surrealdb.go/v2` v2.0.1 supports servers from 3.3.0 up to, but not including, 5.0.
- **4.0 removes the RocksDB engine.** Only mem and SurrealKV remain. Remembrances'
  default `db-path` is a plain path, and Remembrances maps a plain path to RocksDB, so
  most existing embedded users hold a RocksDB store.
- **SurrealKV 1.4 (in 4.0.1) migrates in place on open,** before SurrealDB's own 3.x
  refusal runs:
  - a RocksDB directory: its files are moved to `_rocksdb_backup/`;
  - a 3.x SurrealKV v0.x directory: it is rewritten, and 3.x can no longer open it.
- **Upgrading a store in place from 3.x is experimental and one-way.** It is gated by
  `SURREAL_EXPERIMENTAL_UPGRADE_FROM_3X` or the datastore option
  `experimental_upgrade_from_3x`.
- **Export on 3.x followed by import on 4.x is supported**, with two documented caveats:
  table values in a 3.x dump are dropped, and `/import` returns 422 on any failure.
- **Some SurrealQL behaviour changes in ways that matter here:**
  - `type::record` on a string that is not a record id now errors.
  - FULLTEXT BM25 indexes must be rebuilt, and their scores shift.
  - Rows have no implicit order without `ORDER BY`.
  - A KNN query is refused when the field has no HNSW index.
- **Two majors of the `surrealdb` crate cannot be linked into one binary** without
  doubling the cgo surface. Decision 001 already rejected that for the 2.x to 3.x step.

## Decision

1. **External path.** Move to `surrealdb.go/v2`. One SDK covers servers 3.3.x and
   4.x, so 3.3+ servers remain supported at no extra cost. Servers older than 3.3
   must be upgraded first.
2. **Embedded path.** Supports 4.x only, with the crate at 4.0.1 and the SurrealKV
   engine. There is no build tag for embedded 3.x.
3. **Migration.** `remembrances-mcp migrate-v4` is the supported exit from an
   embedded 3.x store. It follows migrate-v3:
   1. Detect the old store.
   2. Make a mandatory, verified backup.
   3. Export with an external `surreal` 3.x binary.
   4. Import into a new SurrealKV 4 store.
   5. Verify the row count of every table, plus search parity.
   6. Never modify the original store.

   The upstream in-place upgrade is available only behind
   `--in-place-experimental`, and only after the backup. The wrapper reports a RocksDB store with the error prefix
   `UNSUPPORTED_STORAGE_ROCKSDB:` (code -10) and a 3.x SurrealKV store with the prefix
   `OUTDATED_STORAGE_3X:` (code -11). Remembrances maps both to a pointer at
   migrate-v4. External databases get a
   documented export and import runbook, and the same command with ws:// endpoints.
4. **Schema.** Migration v15 rebuilds the FULLTEXT indexes and records the engine
   major in `schema_version`. It is idempotent.
5. **Branching.** The work lives on `feat/surrealdb-4`. `main` stays on 3.x until
   this ADR is accepted and v1 (2026-12-15, on 3.x) has shipped.

## Consequences

- **No 4.x process may open a 3.x store before migrate-v4 has exported it.** That
  includes the server, the wrapper and any `surreal` 4 CLI.
  - The wrapper and Remembrances' startup detect a RocksDB or 3.x SurrealKV
    directory *before* opening it, and refuse it.
  - migrate-v4 opens the source only with a 3.x `surreal` binary.
  - Tests check that a refused store is byte-identical (sha256 of every file) after
    the refusal, on startup and on `migrate-v4 --dry-run`.

- Embedded users must run migrate-v4 once. Startup detects a 3.x or RocksDB store
  and refuses it with an error that points at the command.
- CI runs the integration suite against embedded 4.x and against remote servers
  3.3.x and 4.x.
- The tenancy predicates in `internal/storage/tenancy.go` are re-probed on 4.x. Any
  difference in how they parse or execute is treated as a data-isolation bug and
  blocks acceptance.
- Hybrid-search weights are re-tuned for the new BM25 scores, and regression
  fixtures pin the ranking.

## Alternatives rejected

- **A build tag for embedded 3.x alongside 4.x.** It doubles the wrapper, the CI and
  the release artefacts, for a line upstream no longer develops.
- **In-place upgrade as the default.** It is one-way and experimental, which is
  unacceptable as the only path for user data.
- **Dropping 3.x servers entirely.** Nothing is gained, because the v2 SDK covers
  3.3+ for free.
