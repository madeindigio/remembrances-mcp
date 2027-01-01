# Changelog

## [v3.1.1](https://github.com/madeindigio/remembrances-mcp/compare/v3.1.0...v3.1.1) (2027-01-01)

### Security

* **storage:** Saving, updating and deleting need the write scope. Before,
  they also changed rows in scopes the caller could only read: facts, vector
  memories, events, entities, documents and the code index
  - an update or a delete of something the caller can read but not change
    returns `storage.ErrReadOnlyScope`. Something it cannot read still looks
    as if it did not exist
  - the code editing tools refuse a project the caller can only read, before
    they touch its source files. Watching and indexing it are refused too
  - team mode and a single local user are not affected

### Behaviour changes

* **storage:** To replace or delete content of a shared scope, use a token
  whose write scope is that scope
* **storage:** Saving a fact or a document under a name that exists in another
  readable scope creates one in the write scope and leaves the other
* **indexer:** At startup the server restores only the watch of a project its
  service identity may write. Start the others again by hand

### Upgrading

* No data migration from v3.0.0 or v3.1.0
* Older versions let a caller that could only read a project index it, which
  left rows in that caller's scope. If symbols are missing from the owner's
  searches: the owner deletes the project with `code_delete_project`, the
  other caller does the same, and the owner indexes the project again

## [v3.1.0](https://github.com/madeindigio/remembrances-mcp/compare/v3.0.0...v3.1.0) (2026-11-29)

### Breaking changes

* **storage:** The vector width now comes from the embedding model, and a
  store built at another width is refused instead of padded or truncated
  - at startup the server measures the width with one probe embed (main and
    code embedders; different widths are refused) and builds a new store at
    that width. `GOMEM_EMBEDDING_DIMENSION` (`--embedding-dimension`,
    `embedding-dimension:`) sets it instead, for an embedder that may be
    unreachable at startup. A failed probe (15 s timeout) falls back to the
    store's width; a fresh store with the embedder unreachable now refuses to
    start (`embedding-dimension-probe-failed`): set
    `GOMEM_EMBEDDING_DIMENSION` to start it anyway
  - a store whose HNSW indexes are at another width, or whose vector tables
    disagree, stops startup with `embedding-dimension-mismatch`, both widths
    and the hint `remembrances-mcp reembed`, or `GOMEM_EMBEDDING_DIMENSION=<stored
    width>` to keep working at the stored width (vectors truncated or padded,
    which keeps search quality only for Matryoshka models such as
    `text-embedding-3`). Before, a model of another width
    ran against the 768 schema with every vector silently padded or truncated,
    so searches were meaningless
  - a vector of the wrong width reaching storage (an override that does not
    match the model) is still normalised, now logged once with
    `embedding-width-mismatch` and counted
  - `migrate`, `repair-v13` and `team` default `--embedding-dimension` to the
    store's own width (768 for a new store) instead of always 768

* **kb:** Knowledge-base tool answers change shape; agents that parse them
  must adapt
  - `kb_search_documents` returns one result per document by default (its best
    chunk), with `title`, `tags`, `status`, `doc_created_at`, `doc_updated_at`
    and `score`; `group_by_document: false` returns chunks as before. Outdated
    and superseded documents, and documents past `valid_until`, are hidden
    unless `include_outdated: true`
  - `kb_get_document` returns the whole document (body without front matter)
    with its metadata, resolved links and backlinks under `document`, instead
    of the first chunk. Documents stored before v17 still return their first
    chunk, marked `legacy: true`
  - `kb_add_document` and `kb_delete_document` answer in TOON (`file_path`,
    `origin`, `status`, `tags`, `chunks`, `links`, `warnings`; and `file_path`,
    `database`, `file_removed`) instead of a plain sentence
  - `kb_add_document("notes/x")` now stores the document as `notes/x.md`, the
    same key the watcher uses for the file it writes, instead of indexing it
    twice. `.md` is appended unless the path already ends in `.md`,
    `.markdown` or `.mdx` (`notes/v1.2` is `notes/v1.2.md`, `data.txt` is
    `data.txt.md`); `.markdown` and `.mdx` paths are stored as virtual
    documents, since the watcher indexes `.md` files only. The older key is
    still found by reads and removed on rewrite or delete
  - a failed storage call is reported to the caller as the failed step and a
    fixed code (`storage error (code=kb_search_failed)`), no longer with the
    database error text
  - KB search uses SurrealDB's exact cosine operator (`<|k,COSINE|>`) instead
    of the HNSW index, so that tag, path, date and status filters return
    complete results. Its cost is linear in the number of chunks of the
    caller's scopes (about 10 to 60 ms per 3000 chunks measured)

### Features

* **storage:** Long memories and events are found by their best-matching
  piece (`docs/adr/multi-piece-embeddings.md`)
  - `add_vector`, `update_vector` and `save_event` keep the whole-text vector
    and, for a text longer than one piece (`--chunk-size` / `--chunk-overlap`,
    800 / 100 bytes by default), one vector per piece: memories in the new
    `vector_pieces` table, events in `events.piece_embeddings`. A short text
    is stored exactly as before
  - `search_vectors` and `search_events` score a memory or event by the best
    of its whole-text and piece vectors, one result per memory or event with
    the full text; `search_vectors` results carry `piece_index` when a piece
    gave the score. Limits hold however many pieces a memory has, and ties
    break by id
  - measured with nomic-embed-text-v1.5: a fact at the end of a 3.1k-byte
    memory scores 0.716 (was 0.382), so it outranks memories that merely
    share words with the question
  - updates and deletes invalidate a memory's pieces with the row; pieces carry
    the memory's tenancy, are adopted with it by `--adopt-legacy`, and stay
    out of the change feed (event payloads omit `piece_embeddings`)
  - db-sync deployments store pieces too: the commercial `SyncedStorage` and
    `MergedStorage` wrappers forward `storage.PieceStorage`. Sync operations
    carry the memory row only, never pieces

* **kb:** Document metadata for the knowledge base
  (`docs/adr/kb-document-metadata.md`)
  - YAML front matter: `title`, `tags`, `aliases`, `status`, `superseded_by`,
    `valid_until`, `review_by`, `created`/`created_at`/`date`,
    `updated`/`updated_at`; unknown keys are kept as `front_matter`. Invalid
    YAML never rejects a document: it is indexed whole, with a warning. Only
    the body is embedded, each chunk prefixed with the title
  - tags normalised on write (lowercase, spaces to `-`), hierarchical with `/`
    (a filter on `ops` matches `ops/deploy`), filtered with `tags_mode: any|all`
  - wiki links `[[target]]`, `[[target|label]]`, `[[target#heading]]`, resolved
    at query time against the path, file name and aliases of visible documents;
    ties are reported as ambiguous, unresolved targets are wanted documents
  - document dates `doc_created_at` / `doc_updated_at` from front matter, the
    file mtime or the write time; `kb_search_documents` gains `since`, `until`
    (a date-only `until` covers the whole day), `sort: relevance|updated|created`,
    `recency_half_life_days`, `tags` and `path_prefix`; ties break by path, so
    the order is deterministic
  - obsolescence: `status` `active|draft|outdated|superseded`, `valid_until`
    and `review_by` (results flagged `stale`), with audit fields
    `outdated_by`, `outdated_at` and `outdated_reason`
  - virtual documents: `kb_add_document(..., virtual: true)` stores a document
    in the database only, without a file
  - the `tags` argument of `kb_add_document` is written into the file's front
    matter, so the file and the database agree
  - grouped search ranks up to 500 candidate chunks, so one long document no
    longer pushes the others out of the `limit` results
  - backlinks and related lists count only links that resolve to the
    document, not links whose slug merely matches its file name
* **kb:** Four new tools
  - `kb_list_documents`: list by tags, path and dates without content, newest
    first
  - `kb_update_document_metadata`: change tags, aliases, title, status,
    `superseded_by`, `valid_until` or `review_by` without re-embedding; for a
    file-backed document only the front matter keys it changes are rewritten
    (other keys, unparseable values, comments and key order kept) and the new
    file hash is stored, so the watcher does not re-embed the file. A failed
    file write rolls the change back and the call fails. A `reason` without a
    status change (no `status`, or the status the document already has) is
    refused
  - `kb_mark_outdated`: mark a document outdated, or superseded by a newer one
  - `kb_related_documents`: neighbours scored by links (1.0), backlinks (0.9)
    and shared tags (0.3), or, without a path, the wanted link targets
* **kb:** The watcher keeps documents in sync without losing tool metadata
  - a file whose stored content hash matches is skipped, so re-processing a
    file a tool just rewrote is a no-op
  - the initial scan removes file-backed documents whose file was deleted
    while the server was down. It never removes virtual documents, and skips
    the reconciliation when the KB directory is missing, unreadable or holds no
    `.md` file, so an unmounted disk does not wipe the knowledge base
  - files indexed before v17 (no document row) are re-indexed on the next
    start, which gives them their metadata
  - a file with front matter but an empty body is stored as a document without
    chunks, so its metadata, tags and links stay queryable
  - remove and rename events are debounced, so editors that save by renaming
    a temporary file no longer delete the document; emptying a file deletes
    its document
  - a document recreated after a delete keeps its creation date and
    `created_by`, and a file replacing a virtual document keeps that
    document's creation date and tool metadata
* **kb:** In team mode tags and metadata are shared, any member can mark a
  document outdated (the audit fields record who), and links, backlinks and
  related lists only resolve inside the caller's scopes
  - writes stay in the caller's write scope; updates and deletes act on the
    scope of the document they picked
  - the tools touch the KB files only for callers in the service principal's
    org and write scope (always in single-user and team mode); other callers,
    such as stdio calls of a team-mode server, get virtual documents,
    database-only metadata updates and deletes that keep the file

### Fixes

* **embedder:** Every text is embedded in full; nothing is truncated any more
  - the GGUF context is sized from the model (its training context, capped by
    `--gguf-max-tokens` / `GOMEM_GGUF_MAX_TOKENS`, default 2048 tokens)
    instead of a fixed 384-token context that cut every text at about 405
    bytes
  - a text longer than one call takes (exact token count with GGUF, a byte
    budget for Ollama and OpenAI) is split, its pieces embedded and their
    vectors averaged, on every write and query path; an over-long piece is
    refused by the shim (`ErrTooManyTokens`) and split again instead of
    aborting the process
  - exact token counts need the rebuilt `libllama_shim` (`make` shim target);
    with an older shim the GGUF embedder falls back to a 512-token context and
    a conservative byte budget
  - the code indexer embeds signatures, docstrings, small symbol bodies and
    chunk contents whole (it cut them at 900 bytes behind the wrapper), and
    `reprocess-knowledge-base` and the GGUF example use the same full-text
    path as the server
  - batches go to the model in runs it accepts (GGUF takes 10 texts per call),
    so `save_event` with more than 10 pieces and `reembed` batches no longer
    fail; a text the model skipped in a batch is retried on its own (and split
    when too long) instead of being stored as a zero vector, and pieces whose
    vectors average to nothing fail the call

* **storage:** A memory, event or knowledge base chunk stored with a zero
  vector (no text, or an empty embedding padded to the width) scores 0 in
  vector searches; both engines gave it a NONE or NaN cosine that ranked it
  first

* **storage:** `search_vectors` and `search_documents` return `limit` rows
  under tenancy and validity filters
  - the HNSW operator is kept for the tenancy-only vector searches, where it
    returned exactly k rows in exact order on embedded and remote 4.0.1 even
    with hundreds of nearer rows unreadable or invalidated; searches with
    selective extra filters (KB tags, paths, dates, status) use the exact
    cosine operator. Regression tests pin both on the real engine

### Migrations

* **storage:** Schema migration v18 adds the `vector_pieces` table (piece
  vectors of long memories, HNSW at the configured width) and the optional
  `events.piece_embeddings` field
  - DDL only: no row is rewritten at startup. Existing long memories and
    events are found by their whole-text vector until they are saved again
    or `reembed` builds their pieces

* **cli:** `remembrances-mcp reembed` also builds the search pieces of long
  memories and events that have none, at the same width too (for stores from
  before v18), and rebuilds the pieces of rows whose piece count differs from
  the current `--chunk-size` / `--chunk-overlap` cut; a width change drops
  and rebuilds them. Resumable, counts only

* **cli:** `remembrances-mcp reembed [--dry-run] [--yes] [--verbose]
  [--batch-size N]` re-embeds a store at the width of the configured model
  - reads the server configuration (datastore and model); the server must
    be stopped and the store at the current schema version (`migrate` first)
  - per vector table it drops the HNSW index, re-embeds every row from its
    stored text (memories, events, knowledge base chunks with their title),
    and defines the index at the new width; code vectors are cleared and the
    indexed files marked changed, so re-index each code project afterwards
  - resumable: an interrupted run is refused at startup
    (`reembed-incomplete`) and the next run continues where it stopped.
    Output and logs carry table names and counts only
  - rows without text (a model such as GGUF refuses an empty text) are
    skipped and counted (`empty-text`); they hold a zero vector at the new
    width, so they do not block the run or stay pending

* **storage:** Schema migration v17 adds the `kb_doc` table (one row per
  document and scope) and optional denormalised fields on the
  `knowledge_base` chunk rows (`tag_index`, `status`, `valid_until`,
  `doc_created_at`, `doc_updated_at`, `title`)
  - DDL only: no existing row is rewritten. Existing documents keep working
    through their chunk rows and get a `kb_doc` row when the watcher or a tool
    re-indexes them
  - legacy documents (no `kb_doc` row) have no tags, status or dates, so tag
    and date filters do not match them until they are re-indexed

## [v3.0.0](https://github.com/madeindigio/remembrances-mcp/compare/v2.5.1...v3.0.0) (2026-11-28)

### Breaking changes

* **release:** v3.0.0 ships as release binaries. The Go module path stays
  `github.com/madeindigio/remembrances-mcp/v2`, so `go install ...@v3.0.0` does
  not resolve; the embedded packages carry a library built from
  surrealdb-embedded 5b84378 (SurrealDB 4.0.1)
* **storage:** SurrealDB 4 for the embedded engine and remote servers; SurrealDB 3.x is no longer supported
  - the remote path uses `surrealdb.go/v2` (v2.0.1). `surrealdb.go` v1 could not
    talk to 4.0
  - a remote server older than 4.0 is refused at startup, with a pointer at
    `migrate-v4` (which takes `ws://` / `http://` source and target endpoints)
    and the export/import runbook in the README. Run any pending `repair-v13`
    with v2.5.1 before moving a 3.x server
  - embedded datastores written by SurrealDB 3.x (RocksDB with a plain path, or
    3.x SurrealKV) must be moved with the new `remembrances-mcp migrate-v4`
    before a SurrealDB 4 engine opens them. The startup refuses them without
    touching the files
  - migration v16 records the engine in `schema_version`. On 4.x it rebuilds the
    full-text index, because SurrealDB 4 changed BM25 scoring
  - event search relevance is re-tuned for 4.x BM25:
    `0.4 * s/(s+1) + 0.6 * cosine`, always in [0, 1]. Scores and, in some cases,
    the order of results differ from earlier releases
  - building now needs Go 1.24. The 4.x embedded library needs a stable Rust
    toolchain (1.99)
  - on a fresh 4.x database (compatibility level 4), the migration runner adds
    `MIGRATE EXISTING ROWS` where SurrealDB 4 requires it
  - the Docker images carry both `surreal` 4.0.1 and `surreal3` 3.3.5 (about
    650 MB more) so that `docker run ... migrate-v4` works from the image. This
    is for the migration window only: `surreal3` is planned for removal in the
    first minor release after the 4.x line ships
* **transport:** Serving without authentication on a non-loopback address is
  now a startup error
  - `--mcp-http-addr` and `--http-addr` values that listen on every interface
    or on a public address (`3000`, `:3000` and the `:8080` default included)
    refuse to start when no auth provider is loaded
  - bind a loopback address (`127.0.0.1:3000`), enable `--team-mode`, load an
    auth provider module, or pass `--insecure-no-auth`
    (`GOMEM_INSECURE_NO_AUTH`) to accept the risk explicitly
  - stdio mode is unaffected
* **docker:** The CPU and CUDA images default to team mode
  - they also serve MCP Streamable HTTP on port 3000, next to the HTTP API on
    8080, and put the binary on `PATH` for
    `docker exec <container> remembrances-mcp team init`
  - until a team is created MCP and the HTTP API answer 503 and only `/health`
    answers 200; set `team-mode: false` and `insecure-no-auth: true` to keep
    the previous unauthenticated behaviour

### Features

* **team:** OSS team mode core (`--team-mode`, `GOMEM_TEAM_MODE`)
  - one shared memory for every holder of a valid `rmt_` team token: the team
    org, the team scope as read and write scope, a per-token user for
    attribution only
  - tokens and invite codes carry a 256-bit secret stored only as a SHA-256
    digest and compared in constant time; redeeming an invite is a single
    transaction, so a code is never spent twice
  - team mode refuses to start next to another auth provider and requires
    `--mcp-http` or `--http`; both listeners serve an unauthenticated
    `GET /health`
  - schema migration v15 adds the `team`, `team_token` and `team_invite`
    tables and the `team` scope kind
  - `remembrances-mcp team init|token issue|list|revoke|invite create|list|revoke`
    administers the team over a 0600, peer-uid-checked unix socket
    (`admin.sock` next to the datastore, `admin-socket` to override), or
    offline on the datastore when no server runs; secrets go only to stdout
    or a new 0600 `--token-file` (`REMEMBRANCES_TEAM_TOKEN_FILE`);
    `team init --adopt-legacy` copies the local user's legacy memory into the
    team scope, and `--adopt-legacy-all-users` also the personal memory of
    every other legacy `user_id` label
  - revoking a token also revokes the invites it created, the tokens redeemed
    from them, and in turn their invites
  - members create invites with the `team_create_invite`, `team_list_invites`
    and `team_revoke_invite` MCP tools and `POST /team/invites` (7 days by
    default, at most 30 days ahead and 1000 uses);
    `team-invites: admin-cli` reserves them to the CLI
  - `POST /team/redeem` trades an invite code for a token: unauthenticated,
    rate limited per IP, per /64 for IPv6 (`team-redeem-rate`, default 5 a
    minute), one generic answer for every refused code; `trusted-proxies` (`GOMEM_TRUSTED_PROXIES`,
    default empty) names the reverse proxies whose `X-Forwarded-For` is read,
    right to left, to find the client IP
  - `docs/TEAM_MODE.md`, a README section, and `docker/compose.team.yml` with
    Caddy terminating TLS

### Fixes

* **build:** `scripts/build-libs-cross.sh` defaults `SURREALDB_DIR` to
  `/www/MCP/Remembrances/surrealdb-embedded` (still overridable)
* **build:** the Makefile's library and packaging targets refuse a
  `libsurrealdb_embedded_rs` that does not embed SurrealDB 4
  (`scripts/check-surrealdb-lib.sh`, `SURREALDB_MAJOR`), so a 3.x library cached
  under `build/` can no longer end up in a package

## [v2.5.1](https://github.com/madeindigio/remembrances-mcp/compare/v2.5.0...v2.5.1) (2026-11-28)

v2.5.1 is the first published release of the v2.5 line; v2.5.0 was tagged but
not released. Read the v2.5.0 notes below as well.

### Fixes

* **embedded:** embedded builds open memory and plain-path datastores again
  - the Rust SurrealDB library has no SONAME, so the SurrealDB loader mapped a
    second copy of it next to the one the embedded loader had already loaded
    with RTLD_GLOBAL. The copies interposed each other's symbols, and every
    embedded build failed with "invalid database handle". The loader now
    reuses the exact copy that is already mapped
* **build:** shared-libs variant builds report their version, commit and
  variant instead of "dev"
* **build:** `scripts/release-cross.sh` mounts `${HOME}/www/MCP/Remembrances`
  instead of the literal `~/...` path that docker refused

## [v2.5.0](https://github.com/madeindigio/remembrances-mcp/compare/v2.3.2...v2.5.0) (2026-11-28)

### Breaking changes

* **module:** The Go module path is now `github.com/madeindigio/remembrances-mcp/v2`
  - The released tag line has been `v2.x` since v2.0.0 (February 2026), but the
    module path carried no `/v2` suffix, so Go refused every `v2` version of it:
    `go get github.com/madeindigio/remembrances-mcp@v2.3.2` could not resolve,
    and dependants were stuck on a pseudo-version or a local `replace`
  - importers change one line per import: add `/v2` after the repository name,
    for example
    `github.com/madeindigio/remembrances-mcp/v2/pkg/storage`
  - nothing else changed: no package, symbol or behaviour was touched, and the
    `-X .../pkg/version.*` link flags in the `Makefile` and `.goreleaser.yml`
    were moved to the new path so a release still stamps its version

### Features

* **migrate:** `remembrances-mcp migrate-v4`
  - moves a SurrealDB 3.x datastore (RocksDB, 3.x SurrealKV, or a remote 3.x
    server) to SurrealDB 4
  - backs up and checks the sha256 of every file
  - refuses to start without free disk for the peak, `1.1 x (S + D + max(S, T))`
    (S source, D dumps, T target): 3.3 x S before the export, then the target
    is checked again once the dumps are measured
  - exports with a 3.x binary on a working copy and imports into SurrealKV with
    a 4.x binary
  - checks counts and search parity, and writes a JSON report
  - supports `--dry-run`, and `--in-place-experimental` after the backup
  - for a remote source, requires `--i-have-a-backup`

* **api:** Generated OpenAPI 3.1 document and Postman collection (RM-5)
  - `docs/api/remembrances.openapi.json` and
    `docs/api/remembrances.postman_collection.json`, plus the
    `-tags commercial` pair, are generated from the route registrations by
    `cmd/openapi-gen` (`go generate ./internal/transport/...`)
  - a drift test regenerates them and compares byte for byte, so a route added,
    removed or renamed without regenerating fails the build
  - the transport route table is the registration: `SetupMCPRoutes` walks it and
    module routes document themselves as they are registered
* **transport:** The authenticated principal now reaches storage (RM-10)
  - `PrincipalMiddleware` turns the module authentication layer's `AuthInfo`
    tenancy claims into the `pkg/principal` principal the RM-2 and RM-3
    predicates read; a principal installed by a module is never overridden
  - `mcp_tools.SetDefaultPrincipalResolver` installs the identity of MCP tool
    calls; stdio mode installs the local principal, so `--require-principal` is
    usable there today
  - new `--require-principal` flag (`GOMEM_REQUIRE_PRINCIPAL`), off by default
    in this release and the default from v1
* **storage:** New public `pkg/storage` alias package (ADR 004)
  - `FullStorage`, `Storage`, `StatsProvider`, `CodeStorage`, `ChangeLister`,
    their result types and the `SetRequirePrincipal` / `SetEmbeddingDimension`
    switches are nameable from another module, which is what makes an external
    storage wrapper such as the Alchemai Mem ACL gate writable at all
  - pure aliases, no logic, so there is exactly one definition of each

### Deprecations

* The pre-principal, per-`user_id` API is deprecated and loses support in v1
  (15 December 2026): `user_id` parameters are ignored whenever a principal is
  present, `require_principal` becomes the default, and SurrealDB 2.x
  datastores and the `--sse` transport are removed. Migration path and the full
  table are in the README, section "End of support for the legacy line".

### Fixes

* **storage:** Memories hidden by the v13 upgrade can be recovered with
  `remembrances-mcp repair-v13`
  - the v13 data phase shipped in v2.4.0 attributed at most one batch per
    table pass, so after upgrading from v12 or earlier, memories beyond the
    first 5000 per user and table (and every legacy memory on the remote
    SurrealDB backend, where row counts read as zero) kept no org or scope and
    every tenancy filter hid them. They were never deleted
  - **what to do after upgrading:** if the server prints "N hidden rows found
    from an older version: run remembrances-mcp repair-v13 --dry-run" (with
    " (Q need manual attention)" when some belong to quarantined labels) (it
    also appears in the MCP server instructions, and `/health` reports
    `{"status":"degraded: v13-repair-needed"}` with HTTP 200), stop every
    server that writes to the datastore (embedded or remote; a repair with
    servers running is not supported), run `remembrances-mcp repair-v13
    --dry-run` with the same datastore flags to see what would be recovered,
    then `remembrances-mcp repair-v13` (or `--yes` in a script) to apply it,
    and start the servers again. See "Recovering hidden memories after
    v2.4.0" in the README. If the server prints "Could not check for hidden
    memories; see the log" (`v13-repair-check-failed`), the dry run with
    `--verbose` shows why
  - what the server writes about this (stderr, logs, `/health`, MCP
    instructions) carries counts and fixed codes only, never legacy labels,
    subjects, org ids or record ids; only the operator's `repair-v13` plan on
    stdout names labels, and `--verbose` prints a failure's full error
  - startup only detects: a handful of read-only probes, and it writes
    nothing. The repair attributes each hidden row to the legacy scope v13
    would have given it (personal to its old `user_id`, or org-wide when it
    had none), deduplicates vectors, and rebuilds `idx_kv_hash` and
    `idx_vector_hash` when they are missing
  - recovered rows get versions from the change feed sequence, so feed
    consumers receive them, and keep their own `updated_at`. A recovered fact
    or document whose key or path was saved again while it was hidden is
    superseded by the newer save
  - only rows created before the first repair run are swept (that time, and
    the repair's progress, are kept in `schema_version:repair_v13`, so an
    interrupted run is finished by the next one). One process repairs at a
    time; another gets "retry later" (exit 3, as does a store in use by a
    server; 2 is bad flags, 1 a failure or refusal). Existing legacy principals are
    never overwritten; a `user_id` whose slug collides with another, or whose
    legacy principal id is now taken by something else, is left untouched and
    reported, and everyone else is repaired
  - a repair run that fails exits 1 and can simply be run again
  - the v13 migration itself now loops until every row is attributed and
    fails, before the version bump, if any row is left without an org
  - facts are never deduplicated: the fact content hash covers the value
    only, so two different keys holding the same value are two facts and both
    stay live. Only vector memories are deduplicated, per org and scope. The
    value-only fact hash, and the `idx_kv_hash` uniqueness built on it, are
    being revisited after v1
* **storage:** Saving the same fact key a second time no longer fails
  - the v1 index `idx_kv_user_key` was unique on `(user_id, key)` across the
    whole datastore, and the invalidated row an update leaves behind kept the
    pair, so the second `save_fact` of any key failed with "Database index
    `idx_kv_user_key` already contains ..."; one org's key also blocked
    another org's
  - it is replaced by `idx_kv_scope_user_key` on
    `(org_id, scope, user_id, key, valid_to)`: one live row per key in a scope,
    any number of invalidated ones. Fresh stores get it from v14, existing ones
    at startup
* **mcp:** The code tools and `last_to_remember` no longer read or edit other
  orgs' data (ALCH-T-0104)
  - `code_replace_symbol`, `code_insert_after_symbol`,
    `code_insert_before_symbol` and `code_delete_symbol` resolve the symbol and
    its project under the caller's tenancy before touching a file; another
    org's symbol id answers exactly like one that does not exist
  - `code_find_symbol`, `code_search_pattern`, `code_find_references` and
    `code_list_projects` return only the caller's org and readable scopes;
    `code_list_projects` no longer exposes the tenancy columns
  - `last_to_remember` lists recent entities and documents of the caller's
    scopes only, live rows only; `user_id` is a legacy label and never widens
    what a principal reads, and entity `type` now carries the entity type
  - the tools use the new scoped `storage.CodeSymbolLookup` and
    `storage.RecentActivityLister` interfaces; a test fails the build on any
    new call to the raw `Storage.Query` from `pkg/mcp_tools` or `modules/`
* **storage:** One org could rewrite another org's code project by indexing
  the same `project_id` (ALCH-T-0104)
  - `CreateCodeProject` was an `INSERT ... ON DUPLICATE KEY UPDATE` on the
    globally unique `project_id`, so the duplicate it updated could belong to
    another tenant, and its `root_path` and name were overwritten
  - a `project_id` held by a row the caller cannot see (another org, or a
    scope the caller cannot read) is now refused with the fixed error "code
    project unavailable", which neither echoes the id nor claims absence and
    is also what a missing project, or a check that cannot run, returns;
    nothing is written, and no database error reaches the caller. The
    caller's own project is updated through the tenant predicate
  - `SaveCodeFile`, `SaveCodeSymbol(s)` and `SaveCodeChunk(s)` resolve the
    project under the caller's tenancy before writing and refuse the same
    way, so nothing can be written under a foreign `project_id`
* **mcp:** File paths can no longer reach outside a project root or the
  knowledge base directory (ALCH-T-0104)
  - `code_reindex_file`, the code editing tools and the `kb_*` tools joined a
    caller-supplied or stored path to the root as given, so `../`, an
    absolute path or a symlink read or rewrote files anywhere the server
    could
  - every such join now goes through `internal/pathguard`: absolute paths
    and any `..` component are refused, the resolved target must stay inside
    the resolved root, reads follow a symlink only to a target inside it,
    and writes (the code editing tools, `kb_add_document`,
    `kb_delete_document`) go through no symlink at all
  - the indexer's scanner, the code watcher and the knowledge base watcher
    skip a symlink whose target leaves the root
* **mcp:** For a tenant the code tools work only inside the operator's
  `code-tools-roots` (ALCH-T-0104)
  - the rule follows the caller's provenance, not the `require-principal`
    switch: a caller is the local user only when the call did not come over
    HTTP from another machine (stdio, background work, or a loopback peer with
    no forwarding header while no HTTP authentication provider is
    installed) and its principal is absent or minted by the core's legacy
    path. A reverse proxy on the same host does not make a call local (`Via`,
    `Forwarded` and any `X-Forwarded-*` header mark one), nor does a browser
    (`Origin`) or a request addressed to a non-loopback `Host` (DNS
    rebinding, tunnels), and with team mode, Alchemai Mem or any module auth
    provider installed every HTTP caller is a tenant. A token principal is confined even when it names
    `org:legacy`, and so is an unauthenticated HTTP call from the network,
    including one passing `user_id: "local"`: **behaviour change** for code
    tools reached over HTTP from another machine without authentication,
    which now need `code-tools-roots`
  - `code_index_project`, `code_reindex_file`, the watch tools and the code
    editing tools accept a project root only inside one of the configured
    absolute directories, after resolving symlinks; anything else gets one
    generic "project root is not allowed", whether or not the path exists
  - with no roots configured those tools answer "code tools are disabled in
    multi-tenant mode; set code-tools-roots"
  - new option `code-tools-roots` (`--code-tools-roots`,
    `GOMEM_CODE_TOOLS_ROOTS`, comma-separated, or a YAML list); default
    empty. The local user is unaffected
  - a stored watch restored at startup runs as the service principal, so in
    a multi-tenant deployment (`require-principal` on, an HTTP auth provider
    installed, or an operator-provided service principal) its root is held
    to the current `code-tools-roots`; one outside is not restored, with a
    WARN carrying a code and a count only
* **mcp:** The single code watcher slot belongs to the org that started it
  (ALCH-T-0104)
  - `code_activate_project_watch` from another org no longer stops or
    replaces the running watch. The caller's project is resolved first: an
    unknown project (another org's included) gets the not-found answer, and
    only the caller's own valid project is told "another watch is active",
    which names no project
  - `code_deactivate_project_watch` cannot stop another org's watch; with
    no `project_id` it stops only the caller's own
  - `code_get_watch_status` shows the active project, and
    `previous_project` is returned, only to the org that owns the watch
* **transport:** `/health` answered 200 to every method, including POST and
  DELETE. It answers GET and replies 405 with an `Allow` header otherwise.

### Known issues

* **storage:** General storage logging outside the v13 repair, migration and
  detection paths still writes identifiers (post-v1 follow-up):
  `surrealdb_events.go:92`, `surrealdb_facts.go:62` and `:130`,
  `surrealdb_vectors.go:62` and `:155`, `surrealdb_schema.go` ("Could not
  check if schema_version table exists") and
  `surrealdb_hybrid.go:31` log a user_id or an error text that can carry ids.
  The repair, migration and detection paths, and the result decoder and
  normaliser they read through, log counts and fixed codes only

* **storage:** The startup repair never recovers a row without an org that was
  created after its cutoff (the first start of this release). No binary can
  write one to a migrated store: from v13 on, `org_id` is a required
  `record<org>` and the engine refuses a write that omits it, sets it to NONE
  or unsets it, whatever binary sends it. Only restoring a pre-v13 backup over
  the store, or changing its schema by hand, could produce one. Such rows are
  counted, logged at WARN and left alone. Do not run a binary older than
  v2.4.0 against a migrated store: it does not know the tenant columns, so
  every write it makes is refused
* **storage:** Recovered rows always land in `org:legacy`, whatever its name or
  status. The core does not gate reads on org status, so a suspended legacy
  org does not hide them; the repair logs a WARN when it reuses an
  `org:legacy` whose name or status is not v13's
* **storage:** No row can have an org but no scope: the v2.4.0 backfill set
  both in one statement, and from v13 on the engine refuses a write with
  either missing. Rows without an org created after the repair's cutoff are
  likewise unreachable; the dry run still counts them, nothing else reports
  them
* **cmd:** `repair-v13` does not support running while servers write to the
  datastore, embedded or remote; stop them first (the prompt and `--help`
  say so)
* **storage:** A fact saved again under the same key in a different scope is a
  different fact by design, so the repair does not reconcile facts across
  scopes
* **storage:** Live duplicate vectors that predate the repair, on a store whose
  content hash index is present, are not deduplicated (follow-up; no recovery
  means no new duplicates)
* **cmd:** `migrate --backup` only prints guidance to take a backup with
  `surreal export`; it does not take one (pre-existing, follow-up after v1)

* **storage:** `code_projects.project_id`, `code_files (project_id,
  file_path)` and `code_symbols (project_id, name_path)` are unique across
  the whole datastore, not per org. Two orgs cannot index the same
  `project_id`: the second is refused with "code project unavailable". The
  indexes are to be re-scoped per org after v1
* **mcp:** The code editing tools (`code_replace_symbol`,
  `code_insert_after_symbol`, `code_insert_before_symbol`,
  `code_delete_symbol`) authorise an edit against the caller's readable
  scopes, not its write scope, like the other code write paths
  (`UpdateProjectStatus`, `DeleteSymbolsByFile`, `DeleteCodeProject`). A
  reader of a shared scope in the same org can therefore edit that scope's
  indexed files. Restricting edits to the write scope is deferred: code
  indexed before v13 lives in the org-wide legacy scope and would become
  uneditable
* **indexer:** The code watcher is still one slot for the whole process, so
  while one org watches a project no other org can watch any. A watch
  re-activated at startup runs as the service principal and belongs to the
  service's org. The single slot also inherently reveals that it is busy:
  a caller activating its own valid project learns that some other org is
  watching. A per-org watcher is the redesign planned after v1
* **storage:** UNIQUE indexes that include `valid_to` (`idx_kv_hash`,
  `idx_vector_hash`, `idx_kv_scope_user_key`, `idx_kb_scope_path`) never
  refuse two live rows: SurrealDB 3.2 exempts a row from a UNIQUE index when
  any indexed field is NONE, and a live row's `valid_to` is NONE. The shape
  dates from v14 on main. Facts stay protected by `save_fact`, which
  invalidates the live row before it creates the new one; vector duplicates
  are only collapsed by the dedup pass. The fix proposed for after v1 is a
  non-NONE live marker in the index key in place of `valid_to`

## [v1.18.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.17.3...v1.18.0) (2026-01-23)

### Features

* **db-sync-server:** Add commercial database synchronization module
  ([FINAL](https://github.com-josedigio/madeindigio/remembrances-mcp/modules/commercial/db-sync-server))
  - Real-time asynchronous replication to multiple secondary SurrealDB instances
  - Intelligent query merging with primary database precedence
  - Complete FullStorage interface implementation (64/64 methods)
  - Configurable worker pool, batching, and retry logic
  - Multi-database support with priority-based failover
  - Production-ready with comprehensive test coverage
  - Graceful degradation when secondary databases unavailable
  - Smart deduplication strategies for vectors, documents, and facts
  - No delete propagation (data retention on secondaries)
  - Pause/resume capabilities for maintenance windows

### Documentation

* Add comprehensive db-sync-server documentation
  - Module README with quick start and configuration reference
  - Technical documentation (docs/DB_SYNC_SERVER.md) with architecture deep-dive
  - Complete configuration sample (config.sample.db-sync.yaml)
  - Troubleshooting guide with common issues and solutions
  - Performance tuning guide for different workloads
  - Operational guide with deployment and maintenance procedures
  - Monitoring and observability recommendations
  - Advanced scenarios (multi-region, DR, compliance)

### Notes

* This release completes the 10-phase implementation of the db-sync-server commercial module
* All phases (scaffold, connection, sync queue, dedup, write/read paths, testing, documentation) are complete
* Module is production-ready for enterprise deployments requiring high availability and data redundancy

### [v1.17.3](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.17.1...v1.17.3) (2025-12-20)

#### Fixes

* log lack_session in streamable http mode
([5f17ff1](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/5f17ff1e33afe45f6393e9fa4ef17d860d66e567))
* tools with no properties when type schema of tool is object generates errors
in some clients
([33136d2](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/33136d222007ac095dd4a94db5434375c88cbd40))

### [v1.17.1](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.12...v1.17.1) (2025-12-20)

#### Features

* Add support for streamable http mode
([65f5158](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/65f5158402418a19fbda41d4e66ecf63e38948b7))

#### Fixes

* streamable http port without ':' character
([b16c884](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/b16c884c43657ed5bcc98d5d5d045e50d9de7610))

### [v1.16.12](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.11...v1.16.12) (2025-12-16)

#### Fixes

* renew CUDA libs detection in isntall script for linux
([a1b367e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a1b367e030daf3c186df04536bfb5df4db0cde91))
* error install script
([a4a934d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a4a934dd49fe83559f4e942782f101fa992f9f1f))
* error install script macosx with embedded version
([72a89b5](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/72a89b55a82b871988e7ab349dffc9566849fab5))
* error compiling embedded flavour in Macosx
([38d261e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/38d261e302ae293f9e6dfa075b4f6989e5c786ff))

### [v1.16.11](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.10...v1.16.11) (2025-12-16)

#### Fixes

* compilation errors
([c882eba](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/c882ebaa4310c20eef3787f5e42e4b307701c988))
* Detect AVX-512 CPU set instructions and download the correct version in the
install script
([35f958a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/35f958af326f8a2d846976a79390c56f30f760e0))
* install script
([f1c3c3b](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/f1c3c3be003c586e26a82499af15392626db25cd))
* error in install script when detect the binary
([2d5d306](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/2d5d3064fab726925e8a55026078be338e70416e))
* updated installation script for unix systems
([0d500c5](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0d500c570fed8777f0f74d2774f58c08a8f7251a))

### [v1.16.10](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.9...v1.16.10) (2025-12-15)

#### Fixes

* Error in some mcp clients when llama.cpp outputs debug info
([643c24e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/643c24ebbf3a53391fda610fd0342ff17f2e2096))

### [v1.16.9](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.8...v1.16.9) (2025-12-15)

#### Fixes

* problems locating shared libraries in embedded and no embedded version
([0bc44fc](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0bc44fc5666308da2ddddfa6c5167dc7fdeb149a))
* MacOSX new embedded build options
([4e6808d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/4e6808da5f273275e86e6fcab1028d9ae02bcecb))

### [v1.16.8](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.4...v1.16.8) (2025-12-14)

#### Features

* add version libs
([1ff33af](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/1ff33af84b81f3c59498741c3819fc52595f59e1))
* add variant in version
([d5249de](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d5249de4c5d56b4a57f5dade37865ab79a7fd964))
* purego embedded surrealdb support
([ed2699b](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/ed2699b30daac8147cc28c56e0fb903413c76903))
* change how load shared libraries for use embedded purego option
([2d24a53](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/2d24a53a178b2199205a53a0fe1dcf1a95f9d821))
* Add cuda libraries and full compilation for cuda support
([67c57f4](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/67c57f418efcf453fcbb97d3e5b7f00e197974af))

#### Fixes

* error compiling embedded shared library option
([7c283a5](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7c283a590a4d121e6ee08c7e82fd3c85108b5c5e))

### [v1.16.4](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.16.3...v1.16.4) (2025-12-11)

#### Features

* Add initial instructions with the indexed projects
([e5f1252](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/e5f125243a626372c2ad693cc4ae3523be06ddd3))

#### Fixes

* Fix compilation cuda libs
([5412122](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/54121228b4a0141fdb60e6bd7d407860b4a51d3c))
* error lost compilation with go-llama
([dc192b7](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/dc192b713131ad677fc3f80e33ba57dc687e7328))

### [v1.16.3](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.14.1...v1.16.3) (2025-12-11)

#### Features

* search posible project when activate_project does not found by project id
([8c8760d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/8c8760dc79426dbfa3e18fa892c48ef262cce865))
* return toon format in mcp tools
([34b851e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/34b851eda16747053ab51a954abea2ef5429bc40))
* add compilation options for embeded shared libraries
([a960176](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a960176bd4cb03d8c23252479aae6d874cc4a8fc))
* include shared library for surrealdb_embedded in the binary
([58ba324](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/58ba3247a3281b1845677e604e7276e7bb1c4230))
* return alternatives of no-results returned with a specific user_id, and now
responses are in yaml
([874b90a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/874b90a6c8bc1b5adba3ccbf7533d2305eb3b5c9))

#### Fixes

* Some fixes using surrealdb external
([a41adc0](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a41adc0fe694def033b882b007d73e478d477b46))
* search shared libraries in binary directory, if not found use temporal
folder
([d8cb701](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d8cb701708b9257856a270ff53130033001f5650))
* update install script
([75f3628](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/75f3628803001f2390697c60583c7043913b64c0))
* Docker compilation and upload fixed
([d68ae47](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d68ae4793be8dd50ac3cb6d1d8a98d35de891d78))
* compilation automatic task in osx
([1481856](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/148185658014fce3c36e4eb6510d1ca937c18487))
* enable cuda support for AMD Ryzen CPU
([7f56b7c](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7f56b7c13e6bb329046ac7f9eb7b446ea56e6369))

### [v1.14.1](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.14.0...v1.14.1) (2025-12-03)

#### Fixes

* problem indexing code with tree sitter and python
([c449242](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/c449242fd14a66426834aec159ae5bbc1e46dabc))

## [v1.14.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.13.1...v1.14.0) (2025-12-03)

### Fixes

* problems with timestamps in events tools
([9cb8687](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9cb86875411e15f5989689ed8cd18c3beb8b67a2))
* add slog instead log
([811980e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/811980e8512bf704f62f81e447bd88d1ac77010b))
* indexing code jobs completion error
([7ef87d8](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7ef87d83cbb50fc958a0a1a02431fd345ce389fc))
* fix problems in status of code project indexation
([096a199](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/096a19942c4be82f50bc815a10717a997af503c9))

### [v1.13.1](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.11.0...v1.13.1) (2025-12-01)

#### Features

* refactor code splitting
([2c036d5](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/2c036d526ee1c12bef4a894e3657b91f5af38989))
* **code-monitoring:** implement automatic file monitoring system
([ddb1f9c](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/ddb1f9cd34eb8045e764974205500db32bd63fdd))

## [v1.11.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.9.0...v1.11.0) (2025-11-30)

### Features

* dual code embeddings model
([882abc8](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/882abc8a87e5ebff813e9b0c54e02f191ca2618d))
* add events or logs tools
([ff410a0](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/ff410a0a31191a713037ef4109b48411343cf7f0))

## [v1.9.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.4.6...v1.9.0) (2025-11-30)

### Features

* token reduction in tool description using how-to-use
([34aa10f](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/34aa10f0976c9d47b7b25e22365ad400999085bc))
* documentation of code indexing
([5c6258d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/5c6258dcc8f9b70b45a6b37cbc24946b1b454d2a))
* add code manipulation tools
([a93aaa5](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a93aaa50f02f81e35087a3cc28c8f72965987a70))
* add tools for code search, symbols and patterns
([931a4d9](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/931a4d9d45cff638045de6f375d44377c2990345))
* first mvp of code indexing
([c454e09](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/c454e09bd5a6b50bfdd64512eeb15e445d86ccbd))
* Add installation script
([6626231](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/6626231fe430a6e40dd8ab30458a3bc970b30886))
* add complete documentation and Digio-branded styling
([0bb6994](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0bb699474e2b219c75062d893b19b224bd1d16ad))

### Fixes

* fixes list facts and add a new feature plan
([a9cf036](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a9cf036b73b9cbaad6545c0ae0b734e8b5572427))
* correct About page desktop layout for feature blocks grid
([8401285](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/84012858e6caf61924c84707494b2f38a444723e))
* remove custom head-css.html to fix CSS loading
([9ca50d3](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9ca50d36e1b7b3a8997cace632299cfaed14c68c))
* rename custom CSS to _styles_project.scss for Docsy import
([d1d9a9b](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d1d9a9b378e6a13262c8c12926947dc352fb1ca2))
* configure language-specific menus in hugo.toml
([9f92422](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9f9242275785df22c30c1c3dc9766b3c3d2cc3a2))

### [v1.4.6](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v1.0.0...v1.4.6) (2025-11-22)

#### Features

* Add short place memory
([167ea8a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/167ea8af9afc02cf793c4692233fc6a7904db25b))
* Add support to config file in user config standard path
([6007449](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/6007449d862fdd37e1f4b7af44788cf69cce2b66))
* enable compilation of llama.cpp for all gpu variants
([e1dc8ae](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/e1dc8ae71a79f1bd505329c346bc511b5064579c))

#### Fixes

* problems with update in some tools
([f32ca0b](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/f32ca0b135f76aa0e730b5fec820d93393b37e92))
* error with surreal-embedded, and knowledge base storage
([0237129](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/02371297bfb6a069effaa6e98d80bdbd2759538c))
* update makefile for variants
([0702bd9](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0702bd9accb708a6d3b22821f26eb74bb0470fd2))
* use chunking into database and read big files
([11d5793](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/11d5793f6f48678174407a1d5a9fc72661d64080))

## [v1.0.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.50.3...v1.0.0) (2025-11-18)

### Features

* add osx scripts
([cfd7e1a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/cfd7e1a72b8651ad49762f73384f23f8b51452ff))
* working compilation in osx with shared libraries
([852a786](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/852a786a1dc53092e3bc0c5e40d7ecf042d31860))
* enable cross compilation for linux
([f7b8fbf](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/f7b8fbfd098afee785604e08616f421d592a3389))
* add surrealdb-embedded library
([9251916](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/92519163f45069390a2eed7874facc094c7d1036))
* Add more agents configuration and fix config
([c4740d8](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/c4740d8e1f4303e93e87713a43690be902a79e7a))

### Fixes

* Error nbatch gguf embedded error
([0573904](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/057390427cb7ceb2618c2fab5688771404a8f328))

### [v0.50.3](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.40.0...v0.50.3) (2025-10-27)

#### Features

* refactor surrealdb storage code
([a1af4cb](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a1af4cb419c858243b712656ad8fe7d245ea4411))

#### Fixes

* update stats and user stats
([f581744](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/f581744b5ef43a0246c5cd552aa2403064e81ec7))
* upgrade stats
([c65d9c0](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/c65d9c04a5b05f6413c5f4adefbd839bc9e16b74))
* error working with dates when inserts information
([9339687](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9339687a491fd06a7f989920280f9212bfce0d89))

## [v0.40.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.35.3...v0.40.0) (2025-10-26)

### Features

* Add configuration file and sample
([7e38ac6](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7e38ac64df073948eea8b7cb5d250b1c7d6167f0))

### [v0.35.3](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.30.4...v0.35.3) (2025-10-14)

### [v0.30.4](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.30.3...v0.30.4) (2025-10-26)

#### Features

* Add configuration file and sample
([7e38ac6](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7e38ac64df073948eea8b7cb5d250b1c7d6167f0))
* Update tools descriptions for using user_id as the project name, know the
knowledge base embeddings is update then files in knowledge base path are
created or modified
([d0a25a3](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d0a25a38e890c856447e09f655db822752b4469b))
* change kb_search_documents response to YAML format
([d61cc5d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/d61cc5d8b35d7cce4c30129993af9256b3d5f10d))
* update AI config mcp tools and remove embeddings response from knowledge
base response
([b0bb978](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/b0bb9787b738cfebea232082886bfaf1e6c0d459))
* try to add docker image (not working by now
([0d59abf](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0d59abf7978fa3c3ccb2fd26fb4a13ae87e3cea7))

#### Fixes

* fix timestamps of documents in knowledge base
([28b729e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/28b729eed15e936fdb4571f115b0d9ff0034719d))

### [v0.30.3](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.30.2...v0.30.3) (2025-09-22)

### [v0.30.2](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.30.1...v0.30.2) (2025-09-22)

#### Fixes

* update description of knowledgebase for not using subfolder
([84f3c08](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/84f3c0831cfc76314b9f46d7a00d55a3d5199960))

### [v0.30.1](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.30.0...v0.30.1) (2025-09-12)

#### Features

* add db migration refactor with separated files
([0b8c4c1](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0b8c4c119ebae6da23ca88e5971710ea69ef68f4))

## [v0.30.0](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.29.13...v0.30.0) (2025-09-12)

### Features

* add tests
([9e1a37c](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9e1a37cc2fc4ca2c06e2db0361b4363478ddf531))

### Fixes

* recovering functionality to save knowledge base into fisical md files
([27ae5b8](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/27ae5b86d934e15ae18aa4558c94ad5b0ef49fe0))

### [v0.29.13](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.29.12...v0.29.13) (2025-09-12)

#### Fixes

* update migration for statistics, search and vector search is working
([e222c98](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/e222c98c67a30e421832ea21f219ef69fb1d96ca))

### [v0.29.12](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.29.11...v0.29.12) (2025-09-09)

#### Fixes

* fixed create_relationship
([1dd1e7c](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/1dd1e7c9397a00504e56dc0c493523c7809a9206))

### [v0.29.11](https://github.com-josedigio/madeindigio/remembrances-mcp/compare/v0.28.10...v0.29.11) (2025-09-09)

#### Fixes

* Fixes in get and list remembrances tools
([143b712](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/143b7127eff3083846db5062338c889ba25ac0e1))
* Fixes in some tools for creation remembrances
([3b77a5a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/3b77a5a9c629fd2d6dadb5db72682fe5bca17976))
* **storage:** normalize embeddings to MTREE dim and convert to []float64; add
unit tests
([27dd261](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/27dd261e1e2b818f46a72ddcc8e18fc554a04c39))
* handle the warning about revision of surrealdb
([8ca77ea](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/8ca77ea823c83082d542c6113dd82cd7b867cc73))
* Working version cli argument and starting to test the mcp server at all
([0852947](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/08529475071d6a3dae79e8b75b213c481ac543c6))

### v0.28.10 (2025-08-28)

#### Features

* Add goreleaser and update version automatically
([36fedd1](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/36fedd18afa08759a9ee2995755164e4ed9bcbb3))
* streamable http server option, add more useful tests and memories about this
new transport and how to run the tests
([3d15f49](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/3d15f491bfaad0e756121ec6b21a4a02ec13df3d))
* improve tests
([a20fd55](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/a20fd551b5a833f70db12977bcb01d4691775e76))
* add sse port flag
([0ce0b7d](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0ce0b7d5a5b054ed6bf2a265cf62ef14ce6b1cf1))
* Add control of surrealdb external process when finish the program
([739aefb](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/739aefb4508f1faa6a5ac267be4dc76657ed42d4))
* Add mock tests
([de34f38](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/de34f38a06f4ad0a4504417eaba848268a0b871a))
* Add a start external surreal db in the system
([7d7c3c3](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7d7c3c301a8d1b114999a38d9270dd6d78808fed))
* Add more descriptive tools, improve the ai documentation using serena and
copilot agent instructions, add MCP configuration for copilot
([7306f8a](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/7306f8a741d7f5110ce5ae92b8bcfe7e4f42aae2))
* add log file
([65c6153](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/65c6153a719f43855c059ac0ae2b6456d93f2252))
* add mcp sdk initial
([b298024](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/b29802449582220d24cb9dd613e8fa616cbc0636))
* initial project
([1266a97](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/1266a975e51501b6f57eb2402bd325cede94b595))

#### Fixes

* working stdio tests
([99b3a24](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/99b3a24ebec482db5415565fe255edb95198e0c7))
* problem registering tools
([145e09f](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/145e09fadc2dbdc303d47a66c94d6be52868827a))
* check schema if exists
([9fa7b95](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/9fa7b95c56ffa7b4fac146658dd6b32b46dd61c1))
* problem connecting database, golang doesn't included embedded db. Work in
progress
([0ea8f8e](https://github.com-josedigio/madeindigio/remembrances-mcp/commit/0ea8f8ede66e1dacb5a7f3730ff65d3d2c7d08fb))
