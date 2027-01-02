# ADR: Multi-piece embeddings for long memories and events

- Status: Accepted (2026-11-28)
- Scope: P1 (a), "chunk into several vectors", approved by José.

## Context

`add_vector`, `update_vector` and `save_event` embed one free text into one vector. Since the
full-text embedder (P1 unit A) nothing is cut any more, but one vector per memory still dilutes
a fact buried in a long text. Measured with nomic-embed-text-v1.5 for a fact at the end of a
3.1k-byte memory: whole-text vector 0.382 (the old 405-byte truncation gave 0.376, the mean of
400-byte pieces 0.433), the best single 400-byte piece 0.727, the fact alone 0.869. A short
memory that merely shares a word with the question outranks the long memory that answers it.

Knowledge-base documents and code are already chunked and stay as they are.

## Decision

A long text keeps its whole-text vector and also gets one vector per search piece. A search
scores a memory or event by the best of its whole-text vector and its piece vectors and still
returns one result per memory or event, with the full text.

### Pieces

- Cut by `embedder.FullTextEmbedder.EmbedPieces` (`PieceEmbedder`), with `ChunkText` at the
  server's `--chunk-size` / `--chunk-overlap` (800 / 100 bytes by default, the knowledge-base
  chunk setting). A text that fits one piece has no pieces: its path, rows and results are
  exactly what they were before v18.
- A piece is embedded through the full-text path, so it never exceeds the model limit (a piece
  the model still refuses is split and averaged, never cut). One failing piece fails the write:
  a partial piece set is never stored.
- Pieces are embedded the way the whole text is: `EmbedQuery` for memories, `EmbedDocuments` for
  events.
- Piece size measured through the storage search path (real model, same fixture): 800-byte
  pieces 0.716, 400-byte pieces with 60-byte overlap 0.651. 800 is the default.

### vector_memories: a piece table

Search over memories uses the HNSW index; an array of vectors on the row cannot be indexed, and
a full scan would regress every `search_vectors`. So the pieces get their own table (migration
v18), `vector_pieces`:

| field | type |
|---|---|
| tenancy | `org_id`, `scope`, `created_by`, `visibility`, `source`, `valid_from`, `valid_to`, `created_at`, `updated_at`, `version` |
| `memory` | `record<vector_memories>` (indexed) |
| `piece_index`, `piece_count` | int |
| `embedding` | N numbers, HNSW `idx_vpiece_embedding` at the configured width |

- Writes: the memory row and its pieces are created in one transaction with the caller's tenancy
  (`contentFields()`). Update and delete invalidate the row and its pieces in one transaction
  (pieces are invalidated, not removed, like every row).
- Search (`SearchSimilar`): two KNN reads with only the tenancy and `valid_to` conditions, so
  the HNSW operator returns exactly k rows (unit C's finding): the memory rows by their own
  vector (unchanged) and the pieces, grouped by memory keeping the best piece. The piece read
  over-fetches (`4 * limit`, at least 20, ef at least k) and doubles while the rows it gets cover
  fewer than `limit` memories (up to 1280 rows), so a memory with many near pieces cannot crowd
  the others out. Each read holds the true top `limit` of its kind, so their union ranked by the
  best similarity holds the true top `limit`. Memories found only through a piece are read back
  with the live predicate. Order: similarity, then id. The result reports `piece_index` when a
  piece gave the score.
- `vector_pieces` is in `migrations.VectorIndexes` (`Since: 18`, skipped by v13's index rebuild)
  and `RequiredVectorFields`, so the dimension check at startup and `reembed` cover it.

### events: piece vectors on the row

Event search is already a full scan (it combines BM25, cosine and time filters), so the piece
vectors live on the row in `events.piece_embeddings` (arrays of numbers or NONE, v18) and
the scan scores

    math::max(array::concat([cosine(embedding, $q)],
              array::map(piece_embeddings ?? [], |$e| cosine($e, $q))))

in the relevance expression and in the hybrid candidate filter. An event without pieces scores
its whole-text cosine as before. The shape is probed on embedded and remote 4.0.1
(`cmd/surrealql-probe`, risky observations). No extra table, and team adoption and sync copy the
pieces with the row.

### The type of the vector columns

Since v20 every vector column has the type `any` and an `ASSERT` with what it takes
(`migrations/vector_fields.go`). With a type like `array<float, N>` the engine defines a field for
the elements too, and every `UPDATE` of a row goes through all of them, whatever it changes.
Deleting an event took 1.5 s with 25 pieces and 7 to 13 s with 50; now it takes 0.1 s with 50 and
0.4 s with 200. The columns refuse the same values as before. The one difference is that an
integer or a decimal stays what it is, where it was made a float. Searches read both, and the last
digits of an exact score can change. `INFO FOR TABLE` shows the width in the `ASSERT` and has no
`embedding.*` any more.

`reembed` of a release from before v20 defines the typed columns again, also in a newer store.
Every start looks for them and defines them as above. That changes no row and no index.

### Migration and existing data

v18 is DDL only: a new empty table and one optional field. Nothing is rewritten at startup.
Existing long memories and events get pieces when they are saved again, or with
`remembrances-mcp reembed`, which now has a pieces pass: every live memory and event longer than
the piece size (in characters) without pieces at the target width gets them; it runs at the same
width too, is resumable (a row with pieces at the width, cut into as many pieces as the current
piece size gives, is done) and logs counts only. A row whose stored piece count differs from the
current cut (`--chunk-size` or `--chunk-overlap` changed) is rebuilt. A width
change drops `vector_pieces` rows and `events.piece_embeddings` at the old width (they are
derived) and rebuilds them.

### Team mode, change feed, db-sync

- Change feed: `vector_pieces` is not in the feed (like `kb_doc`; pieces are derived from the
  memory text the feed carries, and a consumer embeds with its own model). `piece_embeddings` is
  stripped from event payloads like `embedding`.
- Team adoption (`--adopt-legacy`): `vector_pieces` is copied after `vector_memories` with the
  memory link pointed at the memory's team copy (`adopt_<key>`), so adopted long memories keep
  their pieces. Events carry theirs on the row.
- `vector_pieces` is not in `MemoryTables` (the v13 backfill, repair and index history).
- db-sync (commercial module): the core reaches pieces through the optional `storage.PieceStorage`
  interface and falls back to the plain write when the storage does not implement it. The
  `SyncedStorage` / `MergedStorage` wrappers forward it, so pieces are stored under db-sync too.
  Sync operations carry the memory row only, never pieces.

## Alternatives considered

- Average of piece vectors (unit A): one vector, still diluted (0.433 measured).
- Pieces on the `vector_memories` row: not indexable by HNSW; every memory search would become
  a full scan.
- A piece table for events too: possible, but event search is a full scan already, so the row
  array costs nothing extra and keeps adoption and sync trivial.
- Pieces only, no whole-text vector: changes every existing store and result, and loses the
  overall-topic match the whole-text vector gives.

## Consequences

- A long memory costs one embedding call per piece plus the whole text, and one row per piece.
- `search_vectors` runs one more KNN read; it is cheap when no pieces exist.
- Pieces built at one piece size stay until the text is saved again or `reembed` runs: changing
  `--chunk-size` does not re-cut stored memories by itself. `reembed` rebuilds rows whose piece
  count differs from the new cut; a change that keeps the count (an overlap tweak, say) and a
  text the new size no longer splits keep their old pieces, which still cover the whole text.
- `reembed`'s pieces pass selects by character length while pieces are cut by bytes: a short
  multi-byte text that got pieces when saved but is not longer than the piece size in characters
  is not rebuilt by `reembed` (saving it again does).
