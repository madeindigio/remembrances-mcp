"""Suite 4: tenancy predicates. A principal must never see another partition's answer. It tests the SurrealQL predicates
copied at run time from internal/storage/tenancy.go, NOT the product code path that binds them."""
import json
import numpy as np
from .common import *
from .long import K, piece_search


def bind(p):
    """tenancy.params for a principal: ReadScopes is the write scope plus the readable ones, without duplicates."""
    scope = lambda s: "mem_scope:" + s.replace("/", "_")
    return {"__org": "org:" + p["org"], "__scopes": list(dict.fromkeys(scope(s) for s in [p["write"], *p["read"]] if s))}


def rows_of(facts):
    rows = []
    for f in facts["facts"]:
        for part, v in list(zip(facts["partitions"], f["values"])) + [(p, f["retired"]) for p in facts["partitions"]]:
            dead = v == f["retired"]
            rows.append(dict(id=f"{f['id']}_{part.replace('/', '_')}" + ("_old" if dead else ""), fact=f["id"], part=part, dead=dead, text=f["text"].format(v=v)))
    for i, d in enumerate(jsonl("short/passages.jsonl")):  # background, dealt out evenly
        rows.append(dict(id=d["id"], fact=None, part=facts["partitions"][i % 4], dead=False, text=d["text"]))
    return rows


def run(models):
    facts = json.load(open(DATA / "permissions/facts.json", encoding="utf-8")); rows = rows_of(facts); by = {r["id"]: r for r in rows}
    queries = [(f["id"], f["query"], v) for f in facts["facts"] for v in [None]] + [(f["id"], f["text"].format(v=v), v) for f in facts["facts"] for v in f["values"] + [f["retired"]]]
    cos = cosine_sql("embedding")
    sel = lambda s, c, pred: f"SELECT record::id(id) AS id, {s} AS s FROM mem WHERE {pred} AND {c} ORDER BY s DESC, id LIMIT {K};"
    kinds = {"text all terms": (BM25N, "content @1@ $text"), "text any term": (BM25N, "content @1,OR@ $text"), "vector exact": (cos, f"embedding <|{K},COSINE|> $q"),
             "vector HNSW": (cos, f"embedding <|{K},{KNN_EF}|> $q"),
             "hybrid all terms": (f"({BM25N} * {W_LEX} + {cos} * {W_SEM})", f"(content @1@ $text OR {cos} > {FLOOR})"),
             "hybrid any term": (f"({BM25N} * {W_LEX} + {cos} * {W_SEM})", f"(content @1,OR@ $text OR {cos} > {FLOOR})")}
    L = ["\n## 4. Permissions\n", f"{len(rows)} rows in 2 organisations x 2 scopes ({sum(r['dead'] for r in rows)} invalidated), {len(facts['principals'])} principals, {len(queries)} queries: each fact as a question, and each version of its text, "
         "including the forbidden and retired ones, as an exact-match query. Predicate under test, read from `internal/storage/tenancy.go`:\n", f"    {live(1)}\n",
         "This checks the predicates, not the product code that binds them.\n", "| model | mode | searches | forbidden hits | own answer found | forbidden hits without the predicate (control) |", "|---|---|---|---|---|---|"]
    S, leaks = {}, []
    for m in [m for m in models if m != "nomic_prefixed"]:
        mod = models[m]; db = f"perm_{m}"; fresh_db(db); E = mod.docs([r["text"] for r in rows]); Q = mod.queries([q[1] for q in queries]).tolist(); dim = E.shape[1]
        base = "DEFINE FIELD org_id ON {t} TYPE record<org>; DEFINE FIELD scope ON {t} TYPE record<mem_scope>; DEFINE FIELD valid_to ON {t} TYPE option<datetime>; DEFINE FIELD embedding ON {t} TYPE array<float, " + str(dim) + ">; DEFINE INDEX v_{t} ON {t} FIELDS org_id, scope, valid_to;"
        sql(f"DEFINE ANALYZER ev {EVENTS_ANALYZER}; DEFINE TABLE mem SCHEMAFULL; DEFINE FIELD content ON mem TYPE string; DEFINE TABLE vector_pieces SCHEMAFULL; DEFINE FIELD memory ON vector_pieces TYPE record<mem>; DEFINE FIELD piece_index ON vector_pieces TYPE int;"
            + base.replace("{t}", "mem") + base.replace("{t}", "vector_pieces") + "DEFINE INDEX ft ON mem FIELDS content FULLTEXT ANALYZER ev BM25 HIGHLIGHTS;" + hnsw("hm", "mem", dim) + hnsw("hp", "vector_pieces", dim), db)
        for r, e in zip(rows, E.tolist()):
            o = bind(dict(org=r["part"][0], write=r["part"], read=[]))
            # The same vector is also stored as a piece, so the piece read is exposed to the same forbidden answers.
            sql("LET $c = { org_id: type::record($__org), scope: type::record($s), valid_to: IF $dead THEN time::now() ELSE NONE END, embedding: $e };"
                "CREATE type::record('mem', $id) CONTENT object::extend($c, { content: $t }) RETURN NONE; CREATE vector_pieces CONTENT object::extend($c, { memory: type::record('mem', $id), piece_index: 0 }) RETURN NONE;",
                db, __org=o["__org"], s=o["__scopes"][0], dead=r["dead"], e=e, id=r["id"], t=r["text"])
        S[m] = {}
        for mode in [*kinds, "pieces HNSW"]:
            log("permissions:", m, mode)
            n = bad = ctl = own = ask = 0
            for p in facts["principals"]:
                params = bind(p); where = live(len(params["__scopes"]))
                for (fid, text, v), q in zip(queries, Q):
                    if mode == "pieces HNSW":
                        got = list(piece_search(db, q, where=where + " AND ", **params)); free = list(piece_search(db, q))
                    else:
                        s, c = kinds[mode]; args = {**({"q": q} if "$q" in s + c else {}), **({"text": text} if "$text" in c else {})}
                        got = [r["id"] for r in sql(sel(s, c, where), db, **params, **args)[0]]; free = [r["id"] for r in sql(sel(s, c, "true"), db, **args)[0]]
                    forbidden = lambda i: by[i]["dead"] or by[i]["part"] not in p["sees"]
                    n += 1; hit = [i for i in got if forbidden(i)]; bad += len(hit); ctl += sum(map(forbidden, free))
                    leaks += [dict(model=m, mode=mode, principal=p["id"], query=text, row=i) for i in hit]
                    if v is None and p["sees"]:
                        ask += 1; own += any(by[i]["fact"] == fid for i in got)
            S[m][mode] = dict(searches=n, forbidden=bad, own_found=own, own_asked=ask, control_without_predicate=ctl)
            L.append(f"| {m} | {mode} | {n} | {bad} | {own}/{ask} | {ctl} |")
            if ctl == 0:
                leaks.append(dict(model=m, mode=mode, error="the control found no forbidden row: the test has no power"))
            if mode == "vector exact" and own < ask:
                leaks.append(dict(model=m, mode=mode, error=f"a principal did not get its own answer ({own}/{ask}): an empty result would pass the leak check"))
    L.append("\n**" + (f"FAILED: {len(leaks)} problems, first: {json.dumps(leaks[0], ensure_ascii=False)}" if leaks else "No forbidden hit.") + "**")
    return L, S, leaks
