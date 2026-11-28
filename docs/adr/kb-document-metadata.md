# ADR: Knowledge-base document metadata, tags, wiki links and virtual documents

- Status: Accepted (2026-11-28)
- Context source: Pando's KB (Pando @976e4a14d), which added tags, wiki links, date sorting,
  YAML front matter, obsolescence and file-less documents to its Remembrances-derived KB.
  Its analysis listed several bugs; this ADR ports the ideas, not the code.

## Context

The Remembrances KB stores only chunk rows in `knowledge_base` (`file_path = "<path>#chunk<i>"`,
`source_file = <path>`). Search is a KNN over chunks with no per-document grouping and no filters.
`kb_get_document` returns chunk 0 instead of the document. Nothing parses front matter, and the
watcher overwrites tool metadata. `kb_add_document("x")` keys the row `x` but writes `x.md`,
which the watcher then indexes as a second document. The watcher never reconciles deletions
that happened while the server was down.

Pando is single-user (SQLite). Remembrances serves a team (team mode: shared org and scope,
per-token user for attribution, no permissions). AlchemAI builds multi-user permissions on top
of Remembrances, so the model must keep tenancy columns and scoped queries everywhere.

## Decision

### 1. A document table next to the chunk table

New SCHEMAFULL table `kb_doc`, one live row per document and scope (migration v17):

| field | type | notes |
|---|---|---|
| tenancy | `org_id`, `scope`, `created_by`, `valid_from`, `valid_to`, `version` | written by `contentFields()`, read with `livePredicate`, like every table |
| `updated_by` | `option<record<app_user>>` | principal of the last write |
| `file_path` | string | canonical logical key (see 6) |
| `slug` | string | normalised path slug |
| `slugs` | array<string> | path slug, basename slug, alias slugs (link resolution, indexed) |
| `title` | option<string> | front matter `title`, else first `# heading` |
| `tags` | array<string> | normalised tags as written |
| `tag_index` | array<string> | tags plus every ancestor of a `a/b/c` tag (`a`, `a/b`) |
| `aliases` | array<string> | |
| `status` | string | `active` (default), `draft`, `outdated`, `superseded` |
| `superseded_by` | option<string> | file path or slug of the newer document |
| `valid_until` | option<datetime> | past it the document counts as outdated |
| `review_by` | option<datetime> | past it results carry `stale: true` (still returned) |
| `outdated_by`, `outdated_at`, `outdated_reason` | option | audit of the last status change |
| `doc_created_at` | datetime | front matter `created`/`created_at`/`date`; else kept from the previous row (the live one, or after a delete the most recently invalidated one of the same path in the write scope); else file mtime or now |
| `doc_updated_at` | datetime | front matter `updated`/`updated_at`; else file mtime (watcher) or now |
| `origin` | string | `file` (backed by a file under the KB dir) or `virtual` |
| `front_matter` | object FLEXIBLE | unknown front-matter keys, JSON-safe |
| `metadata` | object FLEXIBLE | caller metadata (tool argument) |
| `content` | string | full body without front matter |
| `content_hash` | string | sha256 of the raw text (front matter included) |
| `links` | array<object> | `{target_raw, target_slug, heading?, label?, position}` |
| `link_slugs` | array<string> | distinct `target_slug` values (indexed) |
| `chunk_count` | int | |

Indexes: unique `(org_id, scope, file_path, valid_to)`, `slugs`, `link_slugs`, `tag_index`,
`(org_id, scope, doc_updated_at)`.

Chunk rows in `knowledge_base` keep their shape and gain denormalised `option<>` fields so
that search filters run in the query: `tag_index`, `status`, `valid_until`, `doc_created_at`,
`doc_updated_at`, `title`. Both tables are written in one transaction.

Legacy documents (no `kb_doc` row) keep working: reads fall back to the chunk rows, and the
watcher re-indexes a file whose `kb_doc` row is missing.

### 2. Front matter

A document may start with a YAML block (`---` line, YAML, `---` line). Known keys:
`title`, `tags` (list or comma string), `aliases`, `status`, `superseded_by`, `valid_until`,
`review_by`, `created`/`created_at`/`date`, `updated`/`updated_at`. Any other key goes to
`front_matter` (JSON-safe: times become RFC3339 strings, nested maps kept). Invalid YAML: the
document is indexed whole as body, with `front_matter_error` in metadata, never rejected.
Invalid known values (bad status, unparseable date) are dropped with a warning in the tool
result. Front matter from `kb_add_document` content is honoured, unlike Pando.

Only the body is chunked and embedded. When a title exists, each chunk's embedding text is
prefixed with it so that short chunks keep their topic.

### 3. Tags

Normalised on write: trim, lowercase, inner whitespace to `-`, trim `/` and repeated `/`,
drop empties, dedupe, keep order. `a/b/c` is hierarchical: `tag_index` holds `a`, `a/b`,
`a/b/c`, so filtering by `a` matches it; there is no substring matching. Sources: front
matter and the `tags` tool argument (argument wins when given). Search filter
`tags` + `tags_mode: any|all` (default `any`), evaluated in the query on `tag_index`.

### 4. Wiki links

Syntax `[[target]]`, `[[target|label]]`, `[[target#heading]]`, `[[target#heading|label]]`,
single line, ignored inside fenced code blocks and inline code. Slug: lowercase, trim, strip
`.md`/`.markdown`/`.mdx`, runs of spaces, `_` and `-` to one `-`, keep `/`, trim `/`.
Links are stored unresolved on the source document and resolved at query time against the
indexed `slugs` of visible documents (scoped query, so a link never reveals a document of a
scope the caller cannot read). Precedence: path slug, then basename slug, then alias. Ties at
the same level are reported as `ambiguous` with the candidates instead of picking one silently.
Unresolved targets are "wanted" documents. A backlink is a link that resolves to the document
under these rules (or is a tie that includes it): `[[readme]]` resolving to `readme.md` is not
a backlink of `b/readme.md`.

`kb_related_documents(file_path)` scores neighbours: 1.0 per outgoing link, 0.9 per backlink,
0.3 for shared tags (exact, each kind counted once), with reasons, ties by path. Without
`file_path` it lists wanted targets with counts and sources.

### 5. Ordering and dates

`kb_search_documents` gains `sort: relevance|updated|created` (default relevance),
`since`/`until` (RFC3339 or `YYYY-MM-DD`, applied to `doc_updated_at` in the query) and
`recency_half_life_days` (relevance only: `score * 0.5^(age_days / half_life)` on
`doc_updated_at`). Ties break by `file_path` then chunk index, so the order is deterministic.
Results are grouped per document by default (best chunk per document, `group_by_document`
true; grouped searches fetch up to 500 candidate chunks so one long document cannot fill
them); `false` returns chunks as before. Date sorts order the top relevant candidates
(over-fetched), they are not a listing of the newest documents; `kb_list_documents` is.

### 6. Paths and virtual documents

Canonical key: the path relative to the KB root, `/`-separated, cleaned, no leading `/` or
`..`, with `.md` appended unless the last segment already ends in `.md`, `.markdown` or `.mdx`
(case-insensitive): `notes/v1.2` is `notes/v1.2.md` and `data.txt` is `data.txt.md`, which is
what the pre-v17 tools wrote (path + `.md`). Lookups also try the exact legacy key, so
documents written before v17 (`notes/x`) stay reachable.

`kb_add_document(..., virtual: true)` stores a document with `origin = virtual` and writes no
file. Without it, the current behaviour stays: the file is written under the KB directory when
one is configured (`origin = file`), otherwise the document is virtual. The watcher's initial
scan reconciles: it invalidates `origin = file` documents whose file is missing, never virtual
ones, and skips reconciliation when the KB directory is missing or empty (an unmounted disk
must not wipe the KB). When a tool updates the metadata of a file-backed document, the file's
front matter is rewritten so the watcher does not revert it.

The files under the KB directory belong to the service scope: the watcher indexes them as the
service principal (`storage.ServicePrincipal()`). The tools touch the filesystem only when the
caller's write scope is the service principal's (same org and write scope, compared the way
storage scopes rows; in single-scope and team mode they are equal). Otherwise
`kb_add_document` stores the document as virtual and says so in a warning, `kb_get_document`
never falls back to reading a file, `kb_delete_document` never removes one, and a metadata
update leaves the file as it is (with a warning). Only `.md` paths are written as files, since
the watcher indexes `.md` only; `.markdown` and `.mdx` paths are stored virtual with a warning.
The tools write only the front matter keys they change (`kbmeta.SetFrontMatterKeys`; the
`tags` argument of `kb_add_document` included), so the file and the database agree. A
metadata update computes the new file text first, stores its content hash in the same
`UpdateKBDocumentMetadata` call, then writes the file: the watcher event that follows finds
the hash unchanged and re-embeds nothing. If the file write fails, the update is rolled back
and the call fails; if the rollback fails too, the stored hash no longer matches the file and
the watcher re-indexes the file at its next pass, so the file wins. The watcher settles a
removed or renamed file after the same quiet window as a write (an atomic-save editor puts it
back meanwhile), and a file emptied to whitespace invalidates its `origin = file` document.

### 7. Obsolescence

Default search hides `status in [outdated, superseded]` and documents past `valid_until`.
`include_outdated: true` returns them, flagged with `outdated: true`, `status` and
`superseded_by`. Results past `review_by` carry `stale: true`. `kb_get_document` always returns
the document with those fields.

`kb_update_document_metadata(file_path, tags?, aliases?, status?, superseded_by?,
valid_until?, review_by?, title?, reason?)` changes metadata without re-embedding.
`kb_mark_outdated(file_path, superseded_by?, reason?)` is the short form. Both record
`outdated_by`/`outdated_at`/`outdated_reason` on status changes. A `reason` without a status
change is refused (`storage.ErrKBReasonWithoutStatusChange`) rather than dropped.

### 8. Team mode (no permission layer)

Every member can tag, link and mark outdated any document of the team scope; the audit
fields record who did it (`created_by`, `updated_by`, `outdated_by`). Tags are shared, not
personal. All reads, link resolution, backlinks and related lists go through the scoped
predicate, so they only see documents of the caller's scopes; AlchemAI can add permissions on
the same columns. The watcher writes as the service principal.

Writes are scoped like reads, with one narrowing. Saving a document invalidates and replaces
only the rows of that path in the caller's write scope; a copy in another readable scope (org
or team) stays, and the new row shadows it for this caller. A metadata update or a delete acts
on one row, the one `kb_get_document` returns (write scope first), and on that scope's chunks.
Whether the caller may change a row in a scope it only reads follows the rule of every other
update and delete path of the storage layer: any live row of a readable scope may be changed,
and narrowing it is the resolver's job (the scope set it hands over), not this layer's.

### 9. Not ported

Pando's memory upsert through the magic `memory` tag, global `hits`/`importance` counters,
the delete-and-reinsert update (v17 updates in place and keeps `doc_created_at`), and
post-fusion substring tag filtering. Hybrid full-text search on the KB is a separate follow-up.

## Consequences

- Migration v17 adds `kb_doc` and the chunk fields; no data is rewritten. Existing documents
  get a `kb_doc` row when the watcher or a tool re-indexes them.
- New storage methods live in a standalone `KBDocumentStore` interface, asserted for, so the
  commercial wrappers do not break; db-sync forwards it.
- `kb_search_documents` results are per document by default: a visible change for agents.
- `kb_get_document` returns the whole document instead of chunk 0.
