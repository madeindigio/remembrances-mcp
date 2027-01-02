"""Suite 3: HNSW against exact cosine, quality and latency, at the real size and with filler passages."""
import sys, time
import numpy as np
from .common import *
from .long import K
sys.path.insert(0, str(ROOT / "generators"))
from filler import filler

ORG, SCOPE = "org:bench", "mem_scope:bench"
TENANT = {"__org": ORG, "__scopes": [SCOPE]}


def modes():
    """Statements with the product's shape: tenancy predicates first, then the search condition."""
    cos = cosine_sql("embedding")
    sel = "SELECT record::id(id) AS id, {s} AS s FROM mem WHERE " + live(1) + " AND {c} ORDER BY s DESC, id LIMIT " + str(K) + ";"
    hyb = lambda op: sel.format(s=f"({BM25N} * {W_LEX} + {cos} * {W_SEM})", c=f"(content @1{op}@ $text OR {cos} > {FLOOR})")
    return {"text all terms": sel.format(s=BM25N, c="content @1@ $text"), "text any term": sel.format(s=BM25N, c="content @1,OR@ $text"),
            "vector exact": sel.format(s=cos, c=f"embedding <|{K},COSINE|> $q"), "vector HNSW": sel.format(s=cos, c=f"embedding <|{K},{KNN_EF}|> $q"),
            "hybrid all terms": hyb(""), "hybrid any term": hyb(",OR")}


def score_probe(db, queries):
    """What search::score(1) returns for `@1@` inside `(content @1@ $text OR <vector condition>)`, the hybrid's shape.
    Counts rows with a positive score that the same `@1@` does not match on its own."""
    extra = same = total = 0
    for q in queries:
        both = lambda c: {r["id"]: r["s"] for r in sql(f"SELECT record::id(id) AS id, search::score(1) AS s FROM mem WHERE {live(1)} AND {c};", db, **TENANT, text=q["query"])[0]}
        alone, any_, inside = both("content @1@ $text"), both("content @1,OR@ $text"), {i: s for i, s in both("(content @1@ $text OR content != '')").items() if s > 0}
        total += 1; extra += bool(inside.keys() - alone.keys()); same += inside.keys() == any_.keys()
    return dict(queries=total, scores_rows_not_matched_alone=extra, same_rows_as_any_term=same)


def insert(db, ids, texts, vecs, batch=200):
    t = time.time()
    for i in range(0, len(ids), batch):
        sql("FOR $r IN $rows { CREATE type::record('mem', $r.id) CONTENT { org_id: type::record($__org), scope: type::record($__scope), content: $r.t, embedding: $r.e } RETURN NONE; };",
            db, __org=ORG, __scope=SCOPE, rows=[dict(id=a, t=b, e=c.tolist()) for a, b, c in zip(ids[i:i + batch], texts[i:i + batch], vecs[i:i + batch])])
    return time.time() - t


def data():
    sets = {"author": jsonl("short/queries_author.jsonl"), "topic": jsonl("short/queries_topic.jsonl")}
    return jsonl("short/passages.jsonl"), sets, [dict(q, set=s) for s, qs in sets.items() for q in qs]


def units(models, n):
    """The suite in short steps. Every step after `load` measures on the engine that `load` filled."""
    U, docs = [], len(data()[0])
    for m in [m for m in models if m != "nomic_prefixed"]:
        U += [f"scale:{m}:load"] + [f"scale:{m}:{docs}:all"]
        if n:
            U += [f"scale:{m}:fill:{i}" for i in range(0, n, STEP)]
            U += [f"scale:{m}:{docs + n}:{mode}:{s}" for mode in modes() for s in ("author", "topic")] + [f"scale:{m}:drop"]
    return U


STEP = 5000


def run_unit(models, n, unit):
    """Returns the part to store, or None for steps that only change the engine."""
    _, m, *rest = unit.split(":"); mod = models[m]; db = f"scale_{m}"; docs, sets, queries = data()
    if rest == ["drop"]:
        sql("REMOVE TABLE mem;", db); return None
    if rest == ["load"]:
        D = mod.docs([d["text"] for d in docs]); dim = D.shape[1]; fresh_db(db)
        sql(f"DEFINE ANALYZER ev {EVENTS_ANALYZER}; DEFINE TABLE mem SCHEMAFULL; DEFINE FIELD org_id ON mem TYPE record<org>; DEFINE FIELD scope ON mem TYPE record<mem_scope>;"
            f"DEFINE FIELD valid_to ON mem TYPE option<datetime>; DEFINE FIELD content ON mem TYPE string; DEFINE FIELD embedding ON mem TYPE array<float, {dim}>;"
            "DEFINE INDEX i_scope ON mem FIELDS org_id, scope; DEFINE INDEX i_valid ON mem FIELDS org_id, scope, valid_to;"
            "DEFINE INDEX i_text ON mem FIELDS content FULLTEXT ANALYZER ev BM25 HIGHLIGHTS;" + hnsw("i_vec", "mem", dim), db)
        insert(db, [d["id"] for d in docs], [d["text"] for d in docs], D)
        return dict(dim=dim, probe=score_probe(db, queries))
    if rest[0] == "fill":
        i = int(rest[1]); F = mod.docs(filler(n)[i:i + STEP])
        return dict(seconds=insert(db, [f"zz{j:06d}" for j in range(i, i + len(F))], filler(n)[i:i + STEP], F))
    size, which = int(rest[0]), rest[1:]
    rows = sql("SELECT count() AS c FROM mem GROUP ALL;", db)[0][0]["c"]
    assert rows == size, f"{unit}: the engine holds {rows} rows"
    use = [q for q in queries if which == ["all"] or q["set"] == which[1]]
    Q = dict(zip((q["id"] for q in queries), mod.queries([q["query"] for q in queries]).tolist())); out = {}
    for mode, stmt in modes().items():
        if which != ["all"] and mode != which[0]:
            continue
        args = lambda q: {**TENANT, **({"q": Q[q["id"]]} if "$q" in stmt else {}), **({"text": q["query"]} if "$text" in stmt else {})}
        for q in use[:10]:  # warm-up, not counted
            sql(stmt, db, **args(q))
        o = out[mode] = {}
        for q in use:
            p = args(q); t = time.perf_counter(); got = sql(stmt, db, **p)[0]; ms = (time.perf_counter() - t) * 1000
            o[q["id"]] = dict(ms=ms, run=[(r["id"], r["s"]) for r in got])
    return dict(results=out)


def report(parts):
    docs, sets, queries = data()
    L = ["\n## 3. HNSW, exact cosine and latency\n",
         f"Index: `{hnsw('ix', 'mem', 'N')}`, search ef {KNN_EF}, top {K}. Every statement carries the product's tenancy predicates. {len(queries)} queries (both sets), one client, sequential, over local HTTP; query embedding time is not included.",
         "\n**Latencies come from a shared developer machine with other work running: compare modes inside one table, do not quote them as product figures.**\n"]
    S, seen = {}, {}
    for u, p in parts.items():
        seen.setdefault(u.split(":")[1], {})[u] = p
    for m, ps in seen.items():
        load, S[m] = ps[f"scale:{m}:load"], {}
        if "score_probe" not in S:
            p = S["score_probe"] = load["probe"]
            L.append(f"Operator probe: with `@1@` inside `(content @1@ $text OR ...)`, the shape of the product's hybrid query, `search::score(1)` is positive for rows that `@1@` alone does not match in "
                     f"{p['scores_rows_not_matched_alone']} of {p['queries']} queries, and for exactly the rows `@1,OR@` matches in {p['same_rows_as_any_term']}. So the hybrid scores ANY term even though it is written with the all-terms operator.\n")
        sizes = {}
        for u, p in ps.items():
            for mode, r in p.get("results", {}).items():
                sizes.setdefault(int(u.split(":")[2]), {}).setdefault(mode, {}).update(r)
        fill = sum(p.get("seconds", 0) for p in ps.values())
        for size, res in sorted(sizes.items()):
            missing = [mode for mode in modes() if len(res.get(mode, {})) != len(queries)]
            if missing:
                L.append(f"\n### {m}, {size} rows: incomplete, missing {', '.join(missing)}\n"); continue
            runs = {mode: [res[mode][q["id"]]["run"] for q in queries] for mode in modes()}
            lat = {mode: dict(zip(("p50", "p95"), map(float, np.percentile([res[mode][q["id"]]["ms"] for q in queries], [50, 95]))), n=len(queries)) for mode in modes()}
            M = score(runs, queries); hn, ex = runs["vector HNSW"], runs["vector exact"]
            ov = float(np.mean([len({x[0] for x in a} & {x[0] for x in b}) / max(1, len(b)) for a, b in zip(hn, ex)])); short = sum(len(a) < len(b) for a, b in zip(hn, ex))
            L += [f"\n### {m}, {load['dim']} dimensions, {size} rows\n\nHNSW top-{K} overlap with exact: {ov:.3f}; queries where HNSW returned fewer rows than exact: {short}."
                  + (f" Insert of the filler with all indexes: {fill:.0f} s." if size > len(docs) else "") + "\n",
                  "| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |", "|---" * 9 + "|"]
            for mode, x in M.items():
                by = [x[[i for i, q in enumerate(queries) if q["set"] == s], 3].mean() for s in sets]
                L.append(f"| {mode} | {lat[mode]['p50']:.1f} | {lat[mode]['p95']:.1f} | " + " | ".join(f"{y:.3f}" for y in (*x.mean(0), *by)) + " |")
            C, comps = comparison_table(M, [("vector HNSW", "vector exact"), ("text any term", "text all terms"), ("hybrid all terms", "vector exact"), ("hybrid any term", "vector exact"), ("hybrid any term", "hybrid all terms")], f", {m}, {size} rows")
            L += C; S[m][str(size)] = dict(systems=means(M), latency_ms=lat, hnsw_overlap_at_10=ov, hnsw_short_results=short, comparisons=comps)
    return L, S
