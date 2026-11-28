---
title: "Knowledge Base Tools"
linkTitle: "KB Tools"
weight: 10
description: >
  Markdown documents with semantic search, front matter, tags, wiki links, dates and obsolescence
---

The Knowledge Base (KB) stores markdown documents and searches them by meaning.
Each document has one canonical path, optional YAML front matter, normalised
tags, `[[wiki links]]` to other documents, a creation and an update date, and a
status that tells agents whether it is still current.

Documents come from two places:

- **Files** under the knowledge-base directory (`--knowledge-base`,
  `GOMEM_KNOWLEDGE_BASE`). A watcher keeps them in sync with the database.
- **Tools**: `kb_add_document` stores a document, and also writes it as a file
  when a KB directory is configured, unless you ask for a virtual
  (database-only) document. The files belong to the server's service scope:
  see [Who may touch the files](#who-may-touch-the-files).

## Tools at a glance

| Tool | What it does |
|---|---|
| [`kb_add_document`](#kb_add_document) | Add or replace a document (front matter honoured, tags, virtual documents) |
| [`kb_search_documents`](#kb_search_documents) | Semantic search with tag, path and date filters, date sorts and recency decay |
| [`kb_get_document`](#kb_get_document) | The whole document with its metadata, resolved links and backlinks |
| [`kb_list_documents`](#kb_list_documents) | List documents by tags, path and dates, without content |
| [`kb_update_document_metadata`](#kb_update_document_metadata) | Change tags, aliases, title, status or dates without re-embedding |
| [`kb_mark_outdated`](#kb_mark_outdated) | Mark a document outdated, or superseded by a newer one |
| [`kb_related_documents`](#kb_related_documents) | Neighbours of a document, or the wanted link targets |
| [`kb_delete_document`](#kb_delete_document) | Remove a document (and its file when it is file-backed) |

Every answer is in TOON, a compact, structured text format. Dates in answers
are RFC 3339 in UTC. Detailed help for each tool is built in:
`how_to_use("kb")` or `how_to_use("kb_search_documents")`.

A failed storage call is reported as the step that failed and a fixed code,
for example `failed to search documents: storage error (code=kb_search_failed)`;
the underlying database error is not passed on, since it can carry record or
scope ids. The server log carries the same code.

## Tools

### kb_add_document

Ingests a document and embeds it. Adding a path that already exists replaces
the document in place and keeps its creation date.

| Argument | Type | Default | Notes |
|---|---|---|---|
| `file_path` | string | required | Path relative to the KB root, for example `guides/auth.md` or `guides/auth`. See [Paths](#paths-and-the-watcher) |
| `content` | string | required | Full markdown text, at most 500 KB, optionally starting with [front matter](#front-matter) |
| `tags` | array of strings | front matter tags | When given, replaces the front matter tags, in the written file too |
| `metadata` | object | | Caller metadata stored with the document. `source`, `tool`, `total_size`, `chunk_size` and `chunk_overlap` are set by the tool |
| `virtual` | boolean | `false` | Store in the database only, without writing a file |

```json
{
  "file_path": "guides/auth.md",
  "content": "---\ntags: [security]\n---\n# Authentication\n\nTokens are described in [[tokens]].",
  "tags": ["security/auth", "guide"]
}
```

The answer carries `message`, `file_path` (canonical), `origin` (`file` or
`virtual`), `status`, `tags`, `title`, `chunks`, `links` (`total`, `resolved`,
`unresolved`, and `ambiguous` when some link matches several documents) and
`warnings` (front matter values that were dropped, invalid YAML, a path stored
as virtual and why).

The file is written as `content` was given, except for the `tags` argument:
when it is given, the `tags` key of the file's front matter is set to the
normalised tags (or removed for `[]`), and every other key, comment and the key
order are kept. The file and the database therefore agree, and a later edit of
the file by hand keeps the tags.

The document is stored as virtual (database only) instead of as a file when
`virtual` is `true`, when no KB directory is configured, when the path ends in
`.markdown` or `.mdx` (the watcher indexes `.md` files only), and when the
caller is outside the service scope the KB directory belongs to (see
[Who may touch the files](#who-may-touch-the-files)). The last two add a
warning.

Only the body is embedded, not the front matter. When the document has a title,
each chunk is embedded with the title in front of it, so short chunks keep
their topic.

### kb_search_documents

Embeds the query and returns the best matching documents: one result per
document (its best chunk) unless `group_by_document` is `false`. A grouped
search ranks up to 500 candidate chunks before grouping them, so one long
document with many matching chunks does not crowd the others out: the answer
holds up to `limit` different documents.

| Argument | Type | Default | Notes |
|---|---|---|---|
| `query` | string | required | Natural language query |
| `limit` | integer | `10` | At most 100 |
| `tags` | array of strings | | A parent tag matches its children ([Tags](#tags)) |
| `tags_mode` | string | `any` | `any` or `all` |
| `path_prefix` | string | | For example `guides/`. A trailing `/` is kept, so `notes/` does not match `notes-old.md` |
| `since`, `until` | string | | RFC 3339 or `YYYY-MM-DD`, on the document update date ([Dates](#dates-and-sorting)) |
| `sort` | string | `relevance` | `relevance`, `updated` or `created` |
| `recency_half_life_days` | number | | Relevance only: the score halves every N days of document age |
| `include_outdated` | boolean | `false` | Also return outdated and superseded documents, flagged |
| `group_by_document` | boolean | `true` | `false` returns individual chunks |

```json
{
  "query": "how to rotate tokens",
  "tags": ["security"],
  "since": "2026-01-01",
  "recency_half_life_days": 90
}
```

The answer carries `query`, `limit`, `sort`, `count` and `results`. Each result
has `file_path`, `similarity` (cosine), `score` (similarity after recency
decay), `content` (the chunk text), and when known `title`, `tags`, `status`,
`outdated`, `stale`, `superseded_by`, `doc_created_at`, `doc_updated_at` and
`origin`. `chunk_index` appears for ungrouped results and for a best chunk
other than the first. Documents stored before schema v17 are marked
`legacy: true`. When the top result has neighbours, `related_to_top_result`
lists up to five of them (same scoring as
[`kb_related_documents`](#kb_related_documents)).

With no match the answer is a message plus `did_you_mean` and `available_ids`
(document paths you can see).

Invalid arguments are refused with a message that names the valid values: an
unknown `sort` or `tags_mode`, a malformed date, `until` before `since`, a
`path_prefix` with `..`, or `recency_half_life_days` with a date sort.

### kb_get_document

Returns a whole document by path.

| Argument | Type | Default | Notes |
|---|---|---|---|
| `file_path` | string | required | `notes/x` finds `notes/x.md`; documents stored under the pre-v17 key `notes/x` are found too |

```json
{ "file_path": "guides/auth.md" }
```

The answer has `source: database`, `path`, and `document` with `file_path`,
`content` (the full body, without front matter), `title`, `tags`, `aliases`,
`status`, `superseded_by`, `valid_until`, `review_by`, `outdated`, `stale`,
`outdated_by`, `outdated_at`, `outdated_reason`, `doc_created_at`,
`doc_updated_at`, `origin`, `front_matter` (unknown keys), `metadata`,
`created_by`, `updated_by` and `chunk_count`. Empty fields are left out. Next
to it, `links` lists every wiki link with its resolution and `backlinks` lists
the documents linking here.

`kb_get_document` always returns the document, whatever its status: hiding
outdated documents is a search default, not an access rule.

Fallbacks: a document stored before v17 returns its first chunk with
`legacy: true` and a note; re-add it or let the watcher re-index it to get the
full document. A file present in the KB directory but not indexed yet is
returned raw with `source: filesystem`, but only to a caller in the service
scope the directory belongs to; other callers never read the files.

### kb_list_documents

A listing, not a search: no query, no content.

| Argument | Type | Default | Notes |
|---|---|---|---|
| `tags` | array of strings | | A parent tag matches its children |
| `tags_mode` | string | `any` | `any` or `all` |
| `path_prefix` | string | | |
| `since`, `until` | string | | RFC 3339 or `YYYY-MM-DD`, on the document update date |
| `sort` | string | `updated` | `updated` (newest first), `created` (newest first) or `path` |
| `include_outdated` | boolean | `false` | |
| `limit` | integer | `50` | At most 500 |

```json
{ "tags": ["ops"], "since": "2026-11-01", "sort": "updated" }
```

The answer carries `sort`, `limit`, `count` and `documents`, each with
`file_path`, `title`, `tags`, `aliases`, `status`, `outdated`, `stale`,
`superseded_by`, the dates, `origin`, `chunk_count` and the audit fields.

Use `kb_list_documents` to answer "what changed recently" or "everything
tagged X"; `kb_search_documents` answers "what is about X".

### kb_update_document_metadata

Changes the metadata of a document without re-embedding it. Only the fields
you give change; at least one is required.

| Argument | Type | Notes |
|---|---|---|
| `file_path` | string | required |
| `tags` | array of strings | Replaces the tags; `[]` clears them |
| `aliases` | array of strings | Replaces the aliases (names wiki links can use) |
| `title` | string | `""` clears it |
| `status` | string | `active`, `draft`, `outdated` or `superseded` |
| `superseded_by` | string | Path or slug of the newer document; `""` clears it |
| `valid_until` | string | RFC 3339 or `YYYY-MM-DD`; `""` clears it |
| `review_by` | string | RFC 3339 or `YYYY-MM-DD`; `""` clears it |
| `reason` | string | Recorded with a status change; refused without one (no `status`, or the status the document already has) |

```json
{
  "file_path": "guides/auth.md",
  "tags": ["security/auth"],
  "review_by": "2027-03-01"
}
```

For a file-backed document the file is updated as well, so the watcher does
not revert the change. Only the front matter keys of the fields you give are
set or removed; every other key (including values the parser could not read),
the comments, the key order and the body stay as written. The tool stores the
new file's content hash with the metadata change, so the watcher event that
follows the write finds the file unchanged: nothing is re-embedded,
`doc_updated_at` does not move and `updated_by` stays the caller.

If the file cannot be written, the metadata change is rolled back and the call
fails, so the database never says something the file does not. The file is left
as it is, and the change is stored in the database only (`file_updated: false`,
with a warning), when the caller is outside the service scope the KB directory
belongs to (see [Who may touch the files](#who-may-touch-the-files)) or the
file cannot be read.

The answer carries `message`, `document` (the metadata, without content),
`file_updated` and `warnings`.

### kb_mark_outdated

Short form for obsolescence.

| Argument | Type | Notes |
|---|---|---|
| `file_path` | string | required |
| `superseded_by` | string | Path or slug of the newer document. Sets status `superseded` instead of `outdated` |
| `reason` | string | Why. Refused when the document already has the resulting status |

```json
{
  "file_path": "guides/deploy-v1.md",
  "superseded_by": "guides/deploy-v2.md",
  "reason": "moved to the new pipeline"
}
```

The document stays in the knowledge base: default searches and listings hide
it, `include_outdated: true` returns it flagged, and `kb_get_document` always
returns it. To bring it back, set `status: active` with
`kb_update_document_metadata`. The answer has the same shape as
`kb_update_document_metadata`.

### kb_related_documents

Explores the link graph.

| Argument | Type | Default | Notes |
|---|---|---|---|
| `file_path` | string | | Omit it to list the wanted documents |
| `limit` | integer | 10 related, 20 wanted | At most 100 |

```json
{ "file_path": "guides/auth.md", "limit": 5 }
```

With `file_path`, the answer has `related` (each with `file_path`, `score` and
`reasons`), `links` and `backlinks`. Without it, the answer lists `wanted`
targets, each with `slug`, `target` (as written), `count` (how many documents
link to it) and `sources`, most wanted first. See [Wiki links](#wiki-links)
for the scoring.

### kb_delete_document

| Argument | Type | Notes |
|---|---|---|
| `file_path` | string | required |

```json
{ "file_path": "docs/old-guide.md" }
```

Removes the document and its chunks, also those stored under the pre-v17 key
without `.md`. The file under the KB directory is removed when the document is
file-backed and the caller is in the service scope the directory belongs to;
for any other caller the file is kept, with a warning (see
[Who may touch the files](#who-may-touch-the-files)). Virtual documents have
no file. The delete acts on one scope, the one of the document
`kb_get_document` would return; a copy of the same path in another readable
scope stays and is reached by a second call. The answer carries `message`,
`file_path`, `database` (rows deleted), `file_removed` and `warnings`. An
unknown path answers with `did_you_mean` suggestions.

To keep a document's history visible while steering agents away from it,
prefer `kb_mark_outdated`.

## Front matter

A document may start with a YAML block between two `---` lines (the closing
line may also be `...`). A byte-order mark and blank lines before the opening
`---` are allowed.

```markdown
---
title: Deploy guide
tags: [ops/deploy, k8s]
aliases: [Deploying]
status: active
superseded_by: guides/deploy-v2.md
valid_until: 2027-01-01
review_by: 2026-12-31
created: 2026-01-10
updated: 2026-11-28
owner: platform-team
---
# Deploy guide

Before deploying, read [[release checklist]].
```

| Key | Value | Meaning |
|---|---|---|
| `title` | string | Document title. Without it, the first `# heading` of the body (outside code blocks) is the title |
| `tags` | list, or comma-separated string | See [Tags](#tags) |
| `aliases` | list, or comma-separated string | Other names [wiki links](#wiki-links) can use |
| `status` | `active`, `draft`, `outdated`, `superseded` | Default `active`. Case-insensitive |
| `superseded_by` | string | Path or slug of the newer document |
| `valid_until` | date | Past it, the document counts as outdated |
| `review_by` | date | Past it, results carry `stale: true` (still returned) |
| `created`, `created_at`, `date` | date | Creation date (the first valid one, in this order) |
| `updated`, `updated_at` | date | Update date |

Dates are RFC 3339 (`2026-11-28T10:00:00Z`) or `YYYY-MM-DD`, which means
midnight UTC of that day. Unquoted YAML dates work.

- **Unknown keys** (`owner` above) are kept, JSON-safe, in `front_matter` and
  returned by `kb_get_document`. Nested maps are kept; YAML times become
  RFC 3339 strings.
- **Invalid known values** (an unknown status, a date that does not parse, a
  title that is not a string) are dropped, and the answer of
  `kb_add_document` lists a warning for each.
- **Invalid YAML** never rejects a document. The whole text, front matter
  included, is indexed as body, `metadata.front_matter_error` records the
  parser error, and `kb_add_document` warns `front matter ignored: ...`. A
  block that is valid YAML but not a mapping (a list, for example) counts as
  invalid.
- **Front matter with an empty body** is stored as a document without chunks:
  it is not found by semantic search, but its metadata, tags and links are
  listed, linked and returned.

## Tags

Tags come from the front matter, or from the `tags` argument of
`kb_add_document`, which replaces them when given.

**Normalisation** happens on write and on every filter: trim, drop leading
`#` characters, lowercase, turn inner whitespace into `-`, clean the `/` separators (no
empty segments, no leading or trailing `/`, spaces around `/` dropped), drop
empties and duplicates, keep the first-seen order.

| Written | Stored |
|---|---|
| `Security` | `security` |
| `#Release Notes` | `release-notes` |
| ` Ops / Deploy ` | `ops/deploy` |
| `a//b/` | `a/b` |

**Hierarchy.** `ops/deploy/k8s` is a child of `ops/deploy` and of `ops`: a
filter on `ops` matches it. Matching is on whole segments, never on
substrings: `op` does not match `ops`, and `deploy` does not match
`ops/deploy`.

**`tags_mode`.** `any` (default) matches documents with at least one of the
filter tags; `all` requires every one. Both work through the hierarchy:
`{"tags": ["ops", "k8s"], "tags_mode": "all"}` matches a document tagged
`ops/deploy` and `k8s`.

## Wiki links

A link is written inside the body, on one line:

| Syntax | Meaning |
|---|---|
| `[[target]]` | Link to the document `target` |
| `[[target\|label]]` | Same, with a display label |
| `[[target#heading]]` | Link to a heading of `target` (stored, not checked) |
| `[[target#heading\|label]]` | Both |

Links inside fenced code blocks and inline code are ignored. The same target
and heading written twice count once.

**Slugs.** A target is turned into a slug: lowercase, trimmed, a trailing
`.md`, `.markdown` or `.mdx` removed, runs of spaces, `_` and `-` collapsed to
one `-`, `/` kept, leading and trailing `/` dropped. `[[Release Checklist]]`,
`[[release_checklist.md]]` and `[[release-checklist]]` are the same target.

**Resolution** happens at query time, against the documents the caller can
see, so a link written before its target existed resolves as soon as the
target is added. Precedence:

1. the **path slug**: `[[guides/deploy]]` matches `guides/deploy.md`;
2. the **basename slug**: `[[deploy]]` matches `guides/deploy.md`;
3. an **alias**: `[[Deploying]]` matches a document with `aliases: [Deploying]`.

The first level with a match wins. When several documents match at that level
(two `deploy.md` in different folders, for example), the link is reported as
**ambiguous** instead of picking one silently: the link is unresolved and its
`ambiguous` field lists the candidate paths. Write the
path, or add an alias, to disambiguate. Links resolve to outdated documents
too; their status is visible on the target.

**Backlinks** of a document are the links that resolve to it under these rules
(or are ambiguous with it among the candidates), not every link whose slug
happens to match its file name: when `[[readme]]` resolves to `readme.md`, it
is not a backlink of `b/readme.md`. `kb_related_documents` counts links and
backlinks the same way.

**Wanted documents** are targets no visible document answers to.
`kb_related_documents` without `file_path` lists them, most linked first, so
an agent can see which pages the knowledge base is missing. Ambiguous targets
are not wanted: they have candidates.

**Related scoring.** `kb_related_documents(file_path)` scores each neighbour:

| Relation | Score | Reason |
|---|---|---|
| The document links to it | 1.0 | `links to it` |
| It links to the document | 0.9 | `links here` |
| They share at least one tag (exact tag, not hierarchy) | 0.3 | `shared tags: a, b` |

Each kind counts once per neighbour, so a document linked both ways that
shares a tag scores 2.2. Ties are ordered by path.

## Dates and sorting

Every document has two dates:

| Field | Source, in order |
|---|---|
| `doc_created_at` | front matter `created` / `created_at` / `date`; else the value already stored for the path (re-adding keeps it, a file replacing a virtual document keeps it, and a document recreated after a delete keeps the date of the deleted one); else the file's modification time (watcher) or the time of the write (tool) |
| `doc_updated_at` | front matter `updated` / `updated_at`; else the file's modification time (watcher) or the time of the write (tool) |

**`since` and `until`** filter on `doc_updated_at`, inclusive. A date-only
`since` starts at midnight UTC; a date-only `until` covers the whole day, so
`{"since": "2026-11-01", "until": "2026-11-30"}` is all of November. Pass
RFC 3339 times for finer bounds.

**`sort`** in `kb_search_documents`:

- `relevance` (default): by score, highest first;
- `updated` or `created`: newest first, among the most relevant candidates
  (about five times `limit`, at most 500). A date sort orders the relevant
  matches, it is not a listing of the newest documents: use
  `kb_list_documents` for that.

Ties always break by path, then chunk index, so the same query returns the
same order.

**Recency decay.** With `recency_half_life_days: N` (relevance sort only),
`score = similarity * 0.5^(age_days / N)`, where the age is measured from
`doc_updated_at`. With `N = 90`, a document last updated 90 days ago keeps half
its similarity, one updated 180 days ago a quarter. `similarity` stays the raw
cosine.

## Obsolescence

Agents should not act on stale knowledge. A document counts as **outdated**
when its `status` is `outdated` or `superseded`, or when `valid_until` has
passed.

| Status | Meaning |
|---|---|
| `active` | Default; current |
| `draft` | Work in progress; searched like `active` |
| `outdated` | No longer valid |
| `superseded` | Replaced by `superseded_by` |

- **Default search and listing hide outdated documents.**
  `include_outdated: true` returns them, each flagged `outdated: true` with its
  `status` and `superseded_by`, so an agent can follow the pointer to the
  newer document.
- **`review_by`** does not hide anything: past it, results carry
  `stale: true`, a hint that the content should be checked.
- **`kb_get_document`** always returns the document with those fields.
- **`kb_mark_outdated`** sets `outdated`, or `superseded` when
  `superseded_by` is given. `kb_update_document_metadata` sets any status and
  dates.
- **Audit.** Every status change records `outdated_by` (who), `outdated_at`
  (when) and `outdated_reason` (the `reason` argument). An unchanged status
  keeps the previous audit. `updated_by` records the last writer of any kind;
  `created_by` is kept like `doc_created_at`, also when a document is
  recreated after a delete.

A date-only `valid_until` or `review_by` takes effect at midnight UTC of that
day.

## Paths and the watcher

### Canonical paths

Every document has one key, its path relative to the KB root:

- `/`-separated (`\` is converted), cleaned (`a/./b` is `a/b`), case kept;
- `.md` appended unless the last segment already ends in `.md`, `.markdown` or
  `.mdx` (any case): `guides/auth` and `guides/auth.md` are the same document,
  `notes/v1.2` is `notes/v1.2.md` and `data.txt` is `data.txt.md`, the file
  name the tools have always written;
- absolute paths, drive letters, empty paths and paths that escape the root
  with `..` are refused.

Before schema v17, `kb_add_document("notes/x")` stored the rows under
`notes/x` and wrote the file `notes/x.md`, which the watcher then indexed as a
second document. Now both are `notes/x.md`. Reads also try the older key, and
re-adding or deleting the document removes it.

### File and virtual documents

| | `origin: file` | `origin: virtual` |
|---|---|---|
| Created by | a `.md` file in the KB directory, or `kb_add_document` with a KB directory configured | `kb_add_document` with `virtual: true`, with no KB directory configured, for a `.markdown` or `.mdx` path, or for a caller outside the service scope |
| Stored | database and file | database only |
| Metadata updates | also rewrite the changed keys of the file's front matter | database only |
| Deleted when | the file is deleted or emptied, or `kb_delete_document` | `kb_delete_document` only |

A `.markdown` or `.mdx` path keeps its extension and is stored as a virtual
document with a warning: the watcher only indexes `.md` files. If a `.md` file
later appears at the path of a virtual document, the watcher indexes the file
and the document becomes file-backed; it keeps the virtual document's creation
date and the `metadata` given to `kb_add_document`, and takes its tags, status
and other front matter from the file.

### Who may touch the files

The files under the KB directory belong to the server's service scope: the
watcher indexes them as the service principal. A tool touches the filesystem
only when the caller is in the same org and write scope as the service
principal. In single-user mode, and for the members of a
[team](../team-mode/), every caller is; stdio calls of a team-mode server run
as the local single-user memory and are not.

For any other caller:

- `kb_add_document` stores a virtual document, with a warning;
- `kb_get_document` never falls back to reading a file;
- `kb_delete_document` deletes the document but keeps the file, with a warning;
- `kb_update_document_metadata` and `kb_mark_outdated` update the database only
  (`file_updated: false`, with a warning).

### What the watcher does

- **Indexes** every `.md` file under the KB directory at startup and on every
  change. Files over 500 KB are skipped. Events are debounced: a file is
  settled once it has seen no event for a short quiet window (300 ms).
- **Skips unchanged files** by content hash: a file whose stored hash matches
  is not re-embedded. That makes re-processing a file a tool has just written
  (a new document, or a metadata update) a no-op.
- **Keeps tool metadata**: the `metadata` given to `kb_add_document` survives a
  re-index of the file, and so do the stored creation date and author (at
  startup too).
- **Re-indexes legacy documents**: a file whose document was stored before v17
  (chunk rows, no document row) is re-indexed at the next start, which gives
  it its front matter, tags, links and dates.
- **Reconciles deletions** at startup: file-backed documents whose file was
  deleted while the server was down are removed. Reconciliation never removes
  virtual documents, and it is skipped altogether when the KB directory is
  missing, unreadable or holds no `.md` file, so an unmounted or emptied disk
  does not wipe the knowledge base.
- **Deletes** the document when its file is deleted or renamed away while the
  server runs, after the same quiet window, and only if the file is still
  missing then. Editors that save by writing a temporary file and renaming it
  over the original therefore do not delete the document; and if a document is
  recreated at the same path after a delete, it keeps the creation date and
  `created_by` of the deleted one.
- **Deletes** the document of a file that is emptied (empty or whitespace
  only). An empty new file is not indexed; editors that create a file empty and
  write it right after are covered by the quiet window.

### Legacy documents

Documents stored before schema v17 keep working without a migration step:
search returns them (`legacy: true`) and `kb_get_document` returns their first
chunk. They have no tags, status or dates, so tag and date filters do not match
them, recency decay does not apply, and date sorts put them last. Re-add them
with `kb_add_document`, or let the watcher re-index their files, to give them
full metadata.

## Search cost

KB search uses SurrealDB's exact cosine operator rather than the approximate
HNSW index, so that tag, path, date and status filters always return complete
results. Its cost grows linearly with the number of chunks in the caller's
scopes (roughly 10 to 60 ms per 3000 chunks). That suits a knowledge base of
documents; a store with very many chunks will feel it.

## Team mode

In [team mode](../team-mode/) the knowledge base is shared by the team:

- tags, aliases and status are team metadata, not personal labels;
- any member can tag, update, mark outdated or delete any team document;
  `created_by`, `updated_by` and `outdated_by` record who did it;
- links, backlinks, related lists and wanted documents only consider documents
  of the caller's scopes: a link never reveals a document the caller cannot
  read, and a target outside them is reported as wanted;
- files under the server's KB directory are indexed by the watcher as the
  team's service principal, so every member sees them, and every member's
  tool calls read and write those files. stdio calls run as the local
  single-user memory: they do not see the team documents, and their own
  documents are virtual (see [Who may touch the files](#who-may-touch-the-files)).

Writes follow the same scope rules as the rest of the memory.
`kb_add_document` writes in the caller's write scope: it replaces only that
scope's copy of the path, and a copy in another readable scope stays (the new
one shadows it for this caller). `kb_update_document_metadata`,
`kb_mark_outdated` and `kb_delete_document` act on the document
`kb_get_document` returns (the write scope's copy first, else the copy of a
readable scope) and on that scope only: a caller may update or delete any
document of a scope it can read.

## Recommended prompts

```
Add this runbook to the knowledge base at "ops/runbooks/db-failover.md",
tagged ops/database and oncall, and link it to [[ops/runbooks/index]].
```

```
Search the knowledge base for how we rotate API tokens, only documents tagged
security updated this year, favouring recent ones.
```

```
List everything tagged ops/deploy that changed since 2026-11-01.
```

```
"guides/deploy-v1.md" is replaced by "guides/deploy-v2.md": mark it superseded,
reason "new pipeline".
```

```
Which documents does the knowledge base link to that do not exist yet?
```

## Best practices

- **Paths**: use descriptive hierarchical paths (`projects/name/topic.md`);
  the path is the link target of last resort and the key every tool uses.
- **Titles and headings**: start each document with a `# Title`; it becomes the
  title and is embedded with every chunk.
- **Tags**: use a small hierarchy (`ops/deploy`, `ops/database`) and filter on
  the parent.
- **Links**: link by path when a basename is not unique; add `aliases` for the
  names people actually use.
- **Freshness**: set `review_by` on documents that age (runbooks, onboarding);
  mark replaced documents `superseded` instead of deleting them, so agents
  that find the old one are pointed at the new one.
- **Search**: phrase queries as questions; add `recency_half_life_days` when
  newer documents should win.
