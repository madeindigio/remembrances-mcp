"""Suite 2: long documents. Whole-text vector alone against whole text plus pieces, as storage.SearchSimilar merges them."""
import numpy as np
from .common import *
from .embed import OVERLAP, PIECE, chunk_text

K = 10


def piece_search(db, qvec, limit=K, where="", **params):
    """searchVectorPieces: over-fetch 4x, double while fewer than `limit` memories are covered."""
    k = max(limit * 4, 20)
    while True:
        rows = sql(f"SELECT record::id(memory) AS m, piece_index AS i, vector::similarity::cosine(embedding, $q) AS s FROM vector_pieces "
                   f"WHERE {where}embedding <|{k},{max(k, KNN_EF)}|> $q ORDER BY s DESC, m, i LIMIT {k};", db, q=qvec, **params)[0]
        best = {}
        for r in rows:
            if r["m"] not in best or r["s"] > best[r["m"]][0]:
                best[r["m"]] = (r["s"], r["i"])
        if len(best) >= limit or len(rows) < k or k >= 1280:
            return best
        k = min(k * 2, 1280)


def warm(model):
    """Embed everything the suite needs, so that the measuring step finds it in the run's cache."""
    docs = jsonl("long/docs.jsonl")
    for d in docs:
        model.whole(d["text"])
    model.raw([p for d in docs for _, _, p in chunk_text(d["text"], PIECE, OVERLAP)])


def run(models):
    docs, queries = jsonl("long/docs.jsonl"), jsonl("long/queries.jsonl")
    ids = [d["id"] for d in docs]; cut = {d["id"]: chunk_text(d["text"], PIECE, OVERLAP) for d in docs}
    owner = np.array([ids.index(i) for i in ids for _ in cut[i]]); local = [k for i in ids for k in range(len(cut[i]))]
    fresh_db("long")
    sql(f"DEFINE ANALYZER ev {EVENTS_ANALYZER}; DEFINE TABLE doc SCHEMALESS; DEFINE INDEX ft ON doc FIELDS content FULLTEXT ANALYZER ev BM25;", "long")
    for d in docs:
        sql("CREATE type::record('doc', $id) SET content = $t RETURN NONE;", "long", id=d["id"], t=d["text"])
    lex = {op: [[(r["id"], r["s"]) for r in sql(f"SELECT record::id(id) AS id, search::score(1) AS s FROM doc WHERE content @1,{op}@ $t ORDER BY s DESC, id LIMIT {DEPTH};", "long", t=q["query"])[0]]
                for q in queries] for op in ("AND", "OR")}
    runs = {"bm25:en:AND": lex["AND"], "bm25:en:OR": lex["OR"]}
    found, agree = {}, {}
    use = [m for m in models if m != "nomic_prefixed"]
    for m in use:
        log("long: model", m); mod = models[m]
        W = np.array([mod.whole(d["text"]) for d in docs]); P = mod.raw([p for i in ids for _, _, p in cut[i]]); Q = mod.raw([q["query"] for q in queries])
        w, p = Q @ W.T, Q @ P.T
        bp = np.stack([p[:, owner == j].max(1) for j in range(len(ids))], 1); both = np.maximum(w, bp)
        for name, s in (("whole", w), ("pieces_only", bp), ("whole+pieces", both)):
            runs[f"{name}:{m}"] = [ranked(zip(ids, map(float, r))) for r in s]
        for op in ("AND", "OR"):
            runs[f"prod(whole+pieces):{m}+en:{op}"] = [product_fusion(l, dict(zip(ids, map(float, r)))) for l, r in zip(lex[op], both)]
        # The same search on the engine: two HNSW reads merged by the best score.
        db = f"long_{m}"; fresh_db(db); dim = W.shape[1]
        sql("DEFINE TABLE vector_memories SCHEMALESS; DEFINE TABLE vector_pieces SCHEMALESS;" + hnsw("hm", "vector_memories", dim) + hnsw("hp", "vector_pieces", dim), db)
        for j, i in enumerate(ids):
            sql("CREATE type::record('vector_memories', $id) SET embedding = $e RETURN NONE; FOR $p IN $ps { CREATE vector_pieces SET memory = type::record('vector_memories', $id), piece_index = $p.i, embedding = $p.e RETURN NONE; };",
                db, id=i, e=W[j].tolist(), ps=[dict(i=local[k], e=P[k].tolist()) for k in np.flatnonzero(owner == j)])
        eng = []
        for v in Q.tolist():
            s = {r["id"]: r["s"] for r in sql(f"SELECT record::id(id) AS id, vector::similarity::cosine(embedding, $q) AS s FROM vector_memories WHERE embedding <|{K},{KNN_EF}|> $q ORDER BY s DESC, id LIMIT {K};", db, q=v)[0]}
            for i, (x, _) in piece_search(db, v).items():
                s[i] = max(x, s.get(i, -1))
            eng.append(ranked(s.items(), K))
        runs[f"whole+pieces HNSW:{m}"] = eng
        agree[m] = float(np.mean([len({x[0] for x in a[:K]} & {x[0] for x in b[:K]}) / K for a, b in zip(eng, runs[f"whole+pieces:{m}"])]))
        # Does the best piece of the right document contain the answer?
        ok = {}
        for qi, q in enumerate(queries):
            if "answer" not in q:
                continue
            a = q["answer"]; d = ids.index(a["doc"]); text = docs[d]["text"]
            lo, hi = len(text[:a["start"]].encode()), len(text[:a["end"]].encode())
            k = np.flatnonzero(owner == d)[int(np.argmax(p[qi, owner == d]))]; s, e, _ = cut[a["doc"]][local[k]]
            ok.setdefault(q["category"], []).append((s <= lo and hi <= e, runs[f"whole+pieces:{m}"][qi][0][0] == a["doc"] and s <= lo and hi <= e))
        found[m] = {c: [float(np.mean([x[z] for x in v])) for z in (0, 1)] for c, v in ok.items()}
    M = score(runs, queries)
    L = ["\n## 2. Long documents\n", f"{len(docs)} documents of {min(d['words'] for d in docs)} to {max(d['words'] for d in docs)} words, {len(owner)} pieces of at most {PIECE} bytes with {OVERLAP} of overlap, {len(queries)} queries.\n"]
    L += overall_table(M)
    S = dict(systems=means(M), comparisons={}, hnsw_overlap_at_10=agree, answer_piece=found)
    pairs = [(f"whole+pieces:{m}", f"whole:{m}") for m in use] + [(f"whole+pieces:{m}", "bm25:en:OR") for m in use] + [("whole+pieces:bge_m3", "whole+pieces:nomic"), ("bm25:en:OR", "bm25:en:AND")]
    pairs += [("whole+pieces:nomic_q4", "whole+pieces:nomic")] if "nomic_q4" in use else []
    pairs += [(f"prod(whole+pieces):{m}+en:OR", f"whole+pieces:{m}") for m in use]
    C, S["comparisons"]["all"] = comparison_table(M, pairs, ", all long queries"); L += C
    rows = []
    for c in ("buried", "context", "overview"):
        ix = [i for i, q in enumerate(queries) if q["category"] == c]
        rows += [dict(a=f"[{c}] whole+pieces:{m}", b=f"whole:{m}", **paired(M[f"whole+pieces:{m}"][ix, 3], M[f"whole:{m}"][ix, 3])) for m in use]
    S["comparisons"]["per_category"] = holm(rows)
    L += [f"\nWhole text plus pieces against whole text, per category (nDCG@10, Holm over these {len(rows)}):\n", "| A | B | diff | 95% CI | p Holm | wins/losses |", "|---" * 6 + "|"]
    L += [f"| {r['a']} | {r['b']} | {r['diff']:+.3f} | {r['lo']:+.3f} to {r['hi']:+.3f} | {r['p_holm']:.4f} | {r['wins']}/{r['losses']} |" for r in rows]
    show = ["bm25:en:AND", "bm25:en:OR"] + [f"{n}:{m}" for m in use for n in ("whole", "pieces_only", "whole+pieces")]
    L += category_tables(M, queries, show) + category_tables(M, [dict(q, where=f"{q['category']}/{q['position']}") for q in queries], show, "where")[-len(show) - 3:]
    L += ["\nPassage level: share of queries whose best piece of the right document contains the full answer, and share where that document is also ranked first.\n",
          "| model | category | best piece holds the answer | and document first |", "|---|---|---|---|"]
    L += [f"| {m} | {c} | {v[0]:.2f} | {v[1]:.2f} |" for m, x in found.items() for c, v in x.items()]
    L += ["\nTop-10 overlap of the engine's two-read HNSW search with the exact result: " + ", ".join(f"{m} {v:.3f}" for m, v in agree.items()) + "."]
    return L, S
