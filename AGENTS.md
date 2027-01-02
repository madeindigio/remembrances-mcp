# Remembrances‑MCP — Project Instructions

This project is a fully operational Go-based MCP (Model Context Protocol) server implementing a **x-layers memory system** (key-value facts, vector/RAG semantic memories, graph entities/relationships, code, events) backed by SurrealDB and exposing functionality as MCP tools.

## Features

- MCP server support, stdio and http api
- API REST endpoints for memory management
- Integration with embeddings models using LangChain (OpenAI and ollama implemented)
- Plain text knowledge base and vector database support (Surrealdb implemented)
- Knowledge graph and memory graph support
- gguf models support for local embeddings generation and surrealdb embedded database support and external surrealdb database
- Support for llama.cpp with gpu optimizations

## Deveplopment

To build the project, execute the following command:

```bash
make BUILD_TYPE=cuda build 
```

For testing and running the MCP server locally, use:

```bash
xc build-and-copy
```
and request to user to start the MCP server manually.

## Language for documenting, comments, and code implementation

Always use English for all code, comments, and documentation although the user may write in other languages.

## 🛠️ Work Methodology

### Essential First Steps

1. **Activate project monitoring**: Use `code_activate_project_watch` to track changes in this project
2. **Read remembrances**: Use the tools of kb and hybrid_search and read relevant ones for context
3. **Research in codebase**: Use `code_hybrid_search` for current project implementation details
4. **Check the plan**: Review using `last_to_remember` for current tasks

### Development Workflow

- **Planning**: If you are unsure about if you are following a plan, check with `last_to_remember` to see the current plan and confirm with the user if needed, before proceeding. If you don't have a plan, create one, split into phases, save them each fase using `save_fact` and save a summary of the plan using `to_remember`.
- **Implementation**: Write code in small, testable increments. After each increment, run tests to ensure functionality.
- **Code Style**: Follow Go best practices and project-specific coding standards
- **Testing**: Create tests in `tests/` folder (Python files, not in root)

### External Research

- Use web search (google/brave/perplexity) for additional information when needed
- Use Context7 for API documentation and library usage patterns

## 🚨 Important Constraints & Warnings

1. **Embedding dimension**: the schema width comes from the embedder (one probe embed at startup in `cmd/remembrances-mcp/main.go`, or `GOMEM_EMBEDDING_DIMENSION`) via `storage.SetEmbeddingDimension` before `InitializeSchema`. `InitializeSchema` refuses a store whose HNSW widths differ (`ErrEmbeddingDimensionMismatch`, `internal/storage/surrealdb_dimension.go`, read from INFO FOR TABLE by `migrations/dimension_check.go`); never pad/truncate a store into another width. Changing width is the operator-run `remembrances-mcp reembed` (`cmd/remembrances-mcp/reembed.go`, `internal/storage/migrations/reembed.go`), resumable, counts-only output. It takes a store from `migrations.ReembedMinVersion` (v18) on and runs the migrations after the widths, because they refuse a store that a reembed left half way; keep that constant when the target version grows. Nothing may hard-code 768 outside `migrations.DefaultEmbeddingDimension`. Vector columns have `TYPE any` and an `ASSERT`, never `array<float, N>`, which makes every UPDATE of a row slow (`internal/storage/migrations/vector_fields.go`)
2. **Config Validation**: Either OllamaModel or OpenAIKey required - intentional but blocks local dev without setup
3. **SurrealDB Syntax**: Some queries use custom parameterization syntax specific to SurrealDB Go client
4. **Tool Testing**: Mock storage and embedder in tests to avoid external API calls
5. **Schema Changes**: Be careful with migrations - embedded SurrealDB data persistence matters
6. **v13 data repair is operator-run**: startup only detects memories the v2.4.0 backfill hid (degraded code `v13-repair-needed`, read-only); the repair is `remembrances-mcp repair-v13 [--dry-run] [--yes]` (`cmd/remembrances-mcp/repair_v13.go`, `internal/storage/migrations/v13_repair.go`, `v13_plan.go`). Do not make startup write repair data. The fact index re-cut (`fact_index_repair.go`) stays automatic
7. **Log hygiene for the v13 repair, migration and detection paths**: anything they write (stderr, logs, `/health`, MCP instructions) carries counts and fixed reason codes only, never legacy user_id labels, subjects, org ids or record ids. Only the `repair-v13` stdout plan may name labels; `--verbose` prints full errors. `TestRepairMigrationAndDetectionLogsNeverNameLabelsOrgsOrRecords` enforces it for those paths; general storage logging elsewhere is a listed follow-up
8. **SurrealDB 4 only**: one SurrealQL dialect must run on embedded 4.0 and remote 4.0 (`.github/workflows/storage-matrix.yml`; `go run -tags surrealprobe ./cmd/surrealql-probe [-url ws://...]`). A remote 3.x server is refused at connect (`storage.ErrOutdatedRemote`); 3.x is only read by `migrate-v4`, through the `surreal` 3.x binary. Never call `type::record` on a string that may not be a record id (use `keyOfTable`); add `ORDER BY` wherever order matters.
9. **Never let a 4.x engine open a 3.x store**: SurrealKV migrates RocksDB and 3.x SurrealKV stores in place on open. Classify paths with `internal/storage/storedetect` first; moving data is `remembrances-mcp migrate-v4`.
10. **Multi-piece embeddings (v18, `docs/adr/multi-piece-embeddings.md`)**: long memories keep their whole-text vector plus piece vectors in `vector_pieces` (derived rows, invalidated with the memory in the same transaction, not in the change feed); long events keep theirs in `events.piece_embeddings`. Write through `storage.IndexVectorWithPieces` / `UpdateVectorWithPieces` / `SaveEventWithPieces` with `embedder.EmbedPieces`; a storage wrapper must forward `storage.PieceStorage` or pieces are silently skipped
11. **Change feed order (`internal/storage/change_feed.go`, `feed_lease.go`)**: the order is (version, position in `changeFeedTables`, record id as the engine orders it) in the queries, the merge and the cursor; add new tables at the end. A row takes its version when it is written and is seen at commit, so a later version can be seen first. `ListChanges` waits up to `feedSettleTime` (2 s) before it passes a recent row, which covers short writes. A transaction that gives versions to rows of the feed and can take longer must run in `writeWithLease` or `WithFeedLease`, in all the scopes it changes, with the guard first, or consumers lose its rows. Every write sets `updated_at` together with `version`. `ListChanges` must stay one statement, because that is its snapshot. An expired lease is deleted, never ignored
