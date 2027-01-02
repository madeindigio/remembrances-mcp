# Spanish retrieval benchmark

Measures how full-text settings, embedding models, piece vectors, HNSW and the tenancy predicates behave on Spanish
text, with a real SurrealDB 4 engine and local embedding models. It is a measuring tool, not a pass/fail quality gate:
only invalid data or a permission leak makes it fail.

## Run

    NOMIC_Q4_GGUF=/path/to/nomic-embed-text-v1.5.Q4_K_M.gguf ./run.sh

Needs Docker with the local image `surrealdb/surrealdb:v4.0`, Python 3 with numpy, curl, and an Ollama-compatible API
on 127.0.0.1:11434 with `nomic-embed-text` and `bge-m3`. Nothing is downloaded and no cloud API is called.

| variable | meaning |
|---|---|
| `NOMIC_Q4_GGUF` | path of the quantised model file the product documents. Without it that model is reported as not measured |
| `LLAMA_SERVER` | `llama-server` binary for that file, when it is not on `PATH` |
| `FILLER` | filler passages of the scale suite (default 20000, 0 to skip) |
| `OLLAMA_URL`, `IMAGE` | other endpoint or engine image |
| `STEP_PREFIX` | command put in front of every batch of steps (about `BATCH_SECONDS`, 120), for example `flock /path/to/lock` on a shared machine |
| `BENCH_EMB_CACHE` | existing directory to keep embeddings between runs. By default they are deleted at the end |

`./run.sh permissions short long scale` takes any subset of suites. The work is cut into short steps; each stores its part
in `results/raw/` (not committed), and the last step builds `results/RESULTS.md` (tables) and `results/summary.json` from
all stored parts. So suites can be run separately, but parts from other data, engines or models are never mixed. The script starts one in-memory container and, with the
GGUF, one `llama-server`, both on free 127.0.0.1 ports, and stops only those. Nothing here is a Go package or a
`test_*.py` file, so `go test ./...` does not run it. `python3 validate.py` checks the data alone in a second.

Exit codes: 0 finished, 1 invalid data or an error, 3 permission failure.

## Data

Everything is invented. Companies, people, brands and codes were made up; a match with a real one is a coincidence.

| file | content |
|---|---|
| `data/short/passages.jsonl` | 140 passages: 120 Spanish, 10 English, 10 mixed |
| `data/short/queries_author.jsonl` | set `author`: 93 queries in 8 categories, written after the passages by the same author |
| `data/short/topics.tsv`, `queries_topic.jsonl` | set `topic`: 140 queries made by a script from a one-line topic per passage |
| `data/long/docs.jsonl`, `queries.jsonl` | 36 documents of 1,662 to 5,785 words; 144 queries with the answer offsets |
| `data/permissions/facts.json` | 10 facts with a different value per organisation and scope, 5 principals |
| `data/extraction/docs.jsonl` | 40 short documents annotated with entities and relations |
| `data/FROZEN.sha256` | hashes of all data and generators, taken before the first search of this version |
| `generators/` | scripts and authored sources of the generated files, and the run-time filler |

`relevant` maps a passage id to a grade: 2 answers the query, 1 is partly related.

### One author, and what that means

**One language model (Claude) wrote everything: passages, topics, queries, judgements, documents and annotations.** No
person reviewed them and no second system pooled them. The consequences:

- The `author` queries were written knowing the passages, so they share their words and their view of what matters.
- The `topic` set tries to reduce that. Each topic is one line saying what a passage is about; a script that never
  opens the passages turns it into a query (plain phrase, question, chatty message, keywords without accents, typo) and
  derives the judgements. But the author had seen the passages earlier when writing the topic lines. The set is less
  biased, **not** independent, and its judgements are incomplete: another passage may be a fair answer and count as wrong.
- `RESULTS.md` gives, per set, the share of query words found in the answer passage, as a rough measure of this bias.
- Comparisons between systems are more reliable than any absolute number. None of them predicts real traffic.

### Long documents

The facts, queries and sentence banks are authored; a seeded script assembles the documents. The surrounding prose is
therefore repetitive boilerplate, with sentence frames shared inside each group of six documents. Categories:
`buried` (one sentence holds the answer, near the start, middle or end), `context` (six documents state the same
fact with different values, and the sentence does not say which document it is in) and `overview` (what the document is
about).

### Extraction set (no extraction is run)

Entities have `type`, canonical `name`, `aliases` and `mentions`; relations have `subject`, `predicate`, `object` and a
literal `evidence` quote. `must_not_extract` lists negated, outdated or hypothetical statements that an extractor should
not return as facts. Offsets are **Unicode code points**, end exclusive (in Go, index `[]rune(text)`, not the string).
`mentions` gives the first occurrence of each form, not all. `validate.py` checks every quote and mention.

## What each suite does

1. **short**: seven analyzers and four combinations, all terms (`@1,AND@`, the same as the product's `@1@`) and any
   term (`@1,OR@`), exact cosine in numpy, and two fusions: `rrf` (reciprocal rank, k = 60, top 50 of each list) and
   `prod` (the event search formula). `nomic` is called without task prefixes, as the product does; `nomic_prefixed`
   has them. A model named `nomic` is F16, `nomic_q4` is the quantised file.
2. **long**: `whole` (whole-text vector; a text over the model limit is split and averaged, as the product does),
   `whole+pieces` (best of whole text and pieces of 800 bytes with 100 of overlap, `docs/adr/multi-piece-embeddings.md`),
   `pieces_only`, text search, and the same search on the engine as two merged HNSW reads.
3. **scale**: six search modes on the engine with the product's index (cosine, F32; the stored results used EFC 150, M 12, ef 150, and a new run reads them from the source), with 140
   rows and with the filler added: HNSW against exact cosine, latency p50 and p95, quality,
   and a probe of what the hybrid's text score really counts.
4. **permissions**: each principal asks for facts that also exist, with other values, in partitions it may not read or as
   invalidated rows. One forbidden row in any mode fails the run. Two guards keep the check honest: the same searches
   without the predicate must find forbidden rows, and each principal must find its own answer by exact vector search.

Constants (tenancy predicate, index parameters, event weights, analyzer, piece size) are read from the Go sources at run
time, so a change there changes the benchmark or stops it. The code around them is a Python port: **this does not
exercise the product's code path**, and in particular the permission suite proves that the predicates isolate, not that
every product query carries them.

## Reading the HNSW result at 20,140 rows

At 140 rows HNSW returns exactly what exact cosine returns. With the filler its top 10 loses a large part of the true
neighbours and the quality falls sharply (see `RESULTS.md`). A separate one-off check with bge-m3 (not part of
`run.sh`; top-10 overlap with exact cosine / nDCG@10) looked for the cause:

| rows and insertion order | ef 150 | ef 1000 | ef 5000 |
|---|---|---|---|
| 5,140, passages first | 0.818 / 0.670 | 0.997 / 0.943 | 1.000 / 0.959 |
| 20,140, passages first | 0.459 / 0.182 | 0.779 / 0.588 | 0.998 / 0.941 |
| 20,140, shuffled | 0.778 / 0.603 | 0.963 / 0.906 | not measured |

Removing the tenancy predicate changed nothing at ef 150, so the loss is in the index search, not in the filtering.
**This filler is a hard case**: 20,000 passages from a few sentence frames form dense clusters, and the 140 passages that
hold every answer are a small group far from them, inserted first. It shows that the product's index settings can lose
recall at this size. It does not say how much a real store loses; that needs real or more varied text. The index is built
again in every run, so its exact figures vary.

## Metrics and statistics

first@1 (the top result has the best grade), Recall@5 and MRR@10 (any grade), nDCG@10 (gain 2^grade - 1). An empty result
scores 0. Intervals are 95% bootstrap over queries; p values come from a paired sign-flip permutation test (10,000
draws, so 0.0001 is the floor) with Holm correction inside each table. Seeds are fixed. Small changes between runs can
come from the embedding back end.

## Limits

- The corpus is small. The filler is about other subjects (libraries, farms, clubs), so it tests the index and the
  latency more than it makes the questions hard.
- 10 to 14 queries per category in the `author` set and 28 per style in `topic`: read categories as indications.
- `nomic` and `nomic_q4` run on different back ends, so their difference is not purely quantisation.
- `nomic_q4` runs on a `llama-server` build that is not the llama.cpp version embedded in the product.
- Latency is measured on a shared developer machine, with one sequential client, and leaves out query embedding.
- Index size, memory, concurrent load, updates and deletions are not measured.
- `prod:...:AND` in the short and long suites is a simulation that fuses the all-terms result list. **The engine does not
  behave like that**: inside `(content @1@ $text OR cosine > floor)` it gives a text score to rows that match any term.
  For what the product's hybrid query returns, read `hybrid all terms` in the scale suite, which runs it on the engine.

## Changing the data

Edit the authored source, run its generator, then `python3 validate.py --freeze`, and do it **before** looking at results.
Say in the commit that the data changed: results before and after are not comparable.
