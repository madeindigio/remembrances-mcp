"""Suite 1: short passages. Analyzers and operators on the real engine, exact cosine in numpy, fusion of both."""
import random, re, unicodedata
import numpy as np
from .common import *

ANALYZERS = {
    "en": EVENTS_ANALYZER,                                                           # the product's events analyzer
    "en_ascii": "TOKENIZERS blank, class FILTERS lowercase, ascii, snowball(english)",
    "media": "TOKENIZERS blank, class, camel FILTERS lowercase, ascii, snowball(english)",
    "nostem_ascii": "TOKENIZERS blank, class FILTERS lowercase, ascii",
    "es": "TOKENIZERS blank, class FILTERS lowercase, snowball(spanish)",
    "es_ascii_first": "TOKENIZERS blank, class FILTERS lowercase, ascii, snowball(spanish)",
    "es_ascii_last": "TOKENIZERS blank, class FILTERS lowercase, snowball(spanish), ascii",
}
# Several indexes, one per analyzer over a copy of the text; the scores are added.
COMBOS = {
    "es_first+en_ascii": ["es_ascii_first", "en_ascii"], "es_last+en_ascii": ["es_ascii_last", "en_ascii"],
    "es_first+es_last": ["es_ascii_first", "es_ascii_last"], "es_first+nostem": ["es_ascii_first", "nostem_ascii"],
}
FUSED = ["en:AND", "en:OR", "es_ascii_first:AND", "es_ascii_first:OR"]
COPIES = ", ".join(f"t_{n}: $d.text" for n in ANALYZERS)


def insert(docs):
    sql(f"FOR $d IN $docs {{ CREATE type::record('doc', $d.id) CONTENT {{ {COPIES} }} RETURN NONE; }};", "short", docs=[dict(id=d["id"], text=d["text"]) for d in docs])


def setup(docs):
    fresh_db("short")
    sql("".join(f"DEFINE ANALYZER an_{n} {d};" for n, d in ANALYZERS.items()) + "DEFINE TABLE doc SCHEMALESS;" +
        "".join(f"DEFINE INDEX ix_{n} ON doc FIELDS t_{n} FULLTEXT ANALYZER an_{n} BM25;" for n in ANALYZERS), "short")
    insert(docs)


def bm25(names, query, op):
    cond = " OR ".join(f"t_{n} @{i},{op}@ $text" for i, n in enumerate(names))
    sc = " + ".join(f"(search::score({i}) ?? 0)" for i in range(len(names)))
    return [(r["id"], r["s"]) for r in sql(f"SELECT record::id(id) AS id, {sc} AS s FROM doc WHERE {cond} ORDER BY s DESC, id LIMIT {DEPTH};", "short", text=query)[0]]


def terms(q):  # media.SearchTerms
    return [t for t in re.split(r"[^a-z0-9à-ÿ]+", q.lower()) if t]


def lex_score(q, t):  # media.LexicalScore
    ts = terms(q); low = t.lower(); m = sum(x in low for x in ts)
    return min(1.0, 0.7 * m / len(ts) + (0.3 if m == len(ts) and " ".join(ts) in low else 0)) if m else 0.0


def cosines(model, docs, queries):
    D, Q = model.docs([d["text"] for d in docs]), model.queries([q["query"] for q in queries])
    return [dict(zip((d["id"] for d in docs), map(float, row))) for row in Q @ D.T]


def overlap(docs, queries):
    """Share of a query's content words (5-letter prefixes, no accents) found in its best passage: a measure of set bias."""
    strip = lambda s: "".join(c for c in unicodedata.normalize("NFD", s.lower()) if not unicodedata.combining(c))
    pre = lambda s: {w[:5] for w in re.findall(r"\w+", strip(s)) if len(w) > 3}
    text = {d["id"]: pre(d["text"]) for d in docs}
    frame = pre("hola necesito saber algo ayudas dónde explica explican")  # the mechanical wrappers, not content
    return float(np.mean([len(w & text[max(q["relevant"], key=q["relevant"].get)]) / len(w) for q in queries if (w := pre(q["query"]) - frame)]))


def run_set(name, docs, queries, models):
    text = {d["id"]: d["text"] for d in docs}
    runs = {}
    for op in ("OR", "AND"):
        for n, parts in {**{n: [n] for n in ANALYZERS}, **COMBOS}.items():
            runs[f"bm25:{n}:{op}"] = [bm25(parts, q["query"], op) for q in queries]
    runs["substr:terms"] = [ranked([(i, s) for i in text if (s := lex_score(q["query"], text[i])) > 0]) for q in queries]
    runs["substr:whole_query"] = [[(i, 1.0) for i in text if q["query"].lower().strip() in text[i].lower()] for q in queries]
    for m, model in models.items():
        cos = cosines(model, docs, queries)
        runs[f"vec:{m}"] = [ranked(c.items()) for c in cos]
        for l in FUSED:
            runs[f"rrf:{m}+{l}"] = [rrf(a, b) for a, b in zip(runs[f"vec:{m}"], runs[f"bm25:{l}"])]
            runs[f"prod:{m}+{l}"] = [product_fusion(a, c) for a, c in zip(runs[f"bm25:{l}"], cos)]
    M = score(runs, queries)
    empty = {n: sum(not r for r in rs) for n, rs in runs.items()}
    o = lambda s: f"bm25:{s}:OR"
    pairs = [(o("en"), "bm25:en:AND"), (o("es_ascii_first"), o("en")), (o("es_ascii_first"), o("en_ascii")), (o("es_ascii_first"), o("nostem_ascii")),
             ("vec:bge_m3", "vec:nomic"), ("vec:nomic_prefixed", "vec:nomic"), ("vec:bge_m3", o("es_ascii_first"))]
    if "nomic_q4" in models:
        pairs.append(("vec:nomic_q4", "vec:nomic"))
    for m in ("nomic", "bge_m3"):
        pairs += [(f"{k}:{m}+{l}", f"vec:{m}") for k in ("rrf", "prod") for l in ("en:OR", "es_ascii_first:OR")] + [(f"prod:{m}+en:AND", f"vec:{m}")]
    L = [f"\n### Query set `{name}`: {len(queries)} queries\n",
         f"Mean share of query content words present in the answer passage: {overlap(docs, queries):.2f}\n"]
    L += overall_table(M, empty)
    C, comps = comparison_table(M, pairs, f", set `{name}`")
    show = [o("en"), "bm25:en:AND", o("es_ascii_first"), "bm25:es_ascii_first:AND"] + [f"vec:{m}" for m in models] + \
           [f"{k}:{m}+{l}" for m in ("nomic", "bge_m3") for k in ("rrf", "prod") for l in ("en:AND", "en:OR", "es_ascii_first:OR")]
    return L + C + category_tables(M, queries, show), dict(systems=means(M), comparisons=comps)


def vocab_check(docs):
    words = sorted({w for d in docs if d["lang"] == "es" for w in re.findall(r"[a-zñáéíóúü]+", d["text"].lower()) if len(w) > 3})
    strip = lambda w: "".join(c for c in unicodedata.normalize("NFD", w) if not unicodedata.combining(c))
    cion = [w for w in words if w.endswith(("ción", "sión"))]
    pairs = {"accented = typed without accents": [(w, strip(w)) for w in words if strip(w) != w],
             "-ción/-sión singular = plural": [(w, strip(w) + "es") for w in cion],
             "-cion/-sion without accent = plural": [(strip(w), strip(w) + "es") for w in cion]}
    L = ["\n### Vocabulary check: share of word pairs mapped to the same token\n",
         "| analyzer | " + " | ".join(f"{k} (n={len(v)})" for k, v in pairs.items()) + " |", "|---" * (len(pairs) + 1) + "|"]
    for n in ANALYZERS:
        same = [np.mean(sql(f"RETURN $p.map(|$x| search::analyze('an_{n}', $x[0]) = search::analyze('an_{n}', $x[1]));", "short", p=[list(x) for x in v])[0]) for v in pairs.values()]
        L.append(f"| {n} | " + " | ".join(f"{x:.2f}" for x in same) + " |")
    return L


def stress_codes(docs, queries, models, clones=25):
    """Exploratory: clones of each code passage that differ only in the digits of the code."""
    r = random.Random(7); extra = []
    cq = [q for q in queries if q["category"] == "code"]
    pat = re.compile(r"(?:FV-2025|PC|INC|E|BX|J|FA|P)-(\d+)")
    known = {m.group(0) for d in docs for m in pat.finditer(d["text"])}
    text = {d["id"]: d["text"] for d in docs}
    for q in cq:
        target = next(iter(q["relevant"])); code = pat.search(q["query"]); made = set()
        while len(made) < clones:
            new = code.group(0)[:-len(code.group(1))] + "".join(r.choice("0123456789") for _ in code.group(1))
            if new not in known and new not in made:
                made.add(new); extra.append(dict(id=f"z{q['id']}_{len(made)}", text=text[target].replace(code.group(0), new)))
    insert(extra)
    allv = docs + extra
    runs = {f"bm25:en:{op}": [bm25(["en"], q["query"], op) for q in cq] for op in ("OR", "AND")}
    for m in [m for m in models if m != "nomic_prefixed"]:
        cos = cosines(models[m], allv, cq); runs[f"vec:{m}"] = [ranked(c.items()) for c in cos]
        for op in ("OR", "AND"):
            runs[f"prod:{m}+en:{op}"] = [product_fusion(a, c) for a, c in zip(runs[f"bm25:en:{op}"], cos)]
    M = score(runs, cq)
    return [f"\n### Near-identical codes (exploratory)\n\n{len(cq)} code queries over {len(allv)} passages ({clones} clones per target, only the digits differ).\n"] + overall_table(M), means(M)


def run(models):
    docs = jsonl("short/passages.jsonl"); sets = {"author": jsonl("short/queries_author.jsonl"), "topic": jsonl("short/queries_topic.jsonl")}
    setup(docs)
    hits = {op: len(sql(f"SELECT id FROM doc WHERE t_en {op} 'solicitar vacación anual';", "short")[0]) for op in ("@1@", "@1,AND@", "@1,OR@")}
    L = ["\n## 1. Short passages\n", f"{len(docs)} passages. Hits of one three-word probe query per operator: " + ", ".join(f"`{k}` {v}" for k, v in hits.items()) + "."]
    S = {"operator_probe": hits}
    for n, qs in sets.items():
        log("short: set", n); l, S[n] = run_set(n, docs, qs, models); L += l
    L += vocab_check(docs)
    l, S["stress_codes"] = stress_codes(docs, sets["author"], models)
    return L + l, S
