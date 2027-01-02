"""Engine access, constants read from the product sources, metrics and statistics."""
import json, math, os, re, time, urllib.request
from pathlib import Path
import numpy as np

ROOT = Path(__file__).resolve().parents[1]
REPO = ROOT.parents[1]
DATA = ROOT / "data"
URL = f"http://127.0.0.1:{os.environ.get('SURREAL_PORT', '0')}"
SEED, BOOT, DEPTH, RRF_K = 20270101, 10000, 50, 60
METRICS = ["first@1", "recall@5", "mrr@10", "ndcg@10"]


def jsonl(path):
    return [json.loads(l) for l in open(DATA / path, encoding="utf-8")]


def log(*a):
    print(time.strftime("[%H:%M:%S]"), *a, flush=True)


# ---------------------------------------------------------------- engine
_token = []


def auth():
    """Sign in once and use the token: with basic auth the engine hashes the password on every request (about 30 ms)."""
    if not _token:
        res = json.loads(http(URL + "/signin", b'{"user": "root", "pass": "root"}', {"Accept": "application/json", "Content-Type": "application/json"}))
        _token.append("Bearer " + res["token"])
    return _token[0]


def http(url, body=None, headers=None, timeout=900):
    with urllib.request.urlopen(urllib.request.Request(url, data=body, headers=headers or {}), timeout=timeout) as r:
        return r.read()


def sql(statement, db="bench", **params):
    """Run statements over HTTP RPC with bound parameters; returns one result per statement."""
    body = json.dumps({"id": 1, "method": "query", "params": [statement, params]}, ensure_ascii=False).encode()
    res = json.loads(http(URL + "/rpc", body, {"Content-Type": "application/json", "Accept": "application/json",
                                               "Authorization": auth(), "surreal-ns": "bench", "surreal-db": db}))
    if res.get("error"):
        raise RuntimeError(f"{res['error']}\n{statement[:400]}")
    for r in res["result"]:
        if r["status"] != "OK":
            raise RuntimeError(f"{r}\n{statement[:400]}")
    return [r["result"] for r in res["result"]]


def fresh_db(db):
    body = f"DEFINE NAMESPACE IF NOT EXISTS bench; USE NS bench; DEFINE DATABASE {db};".encode()
    out = json.loads(http(URL + "/sql", body, {"Accept": "application/json", "Authorization": auth()}))
    assert all(r["status"] == "OK" for r in out), out


def engine_version():
    return http(URL + "/version").decode().strip()


# ---------------------------------------------------------------- constants taken from the Go sources
def go_const(file, name):
    """Value of a Go string or number constant, resolving `"a" + other + "b"` in the same file. Fails if it moved."""
    src = (REPO / file).read_text(encoding="utf-8")
    m = re.search(rf"^\s*(?:const\s+)?{name}\s*=\s*(.+)$", src, re.M)
    if not m:
        raise SystemExit(f"{file}: constant {name} not found; the benchmark must follow the product source")
    expr = m.group(1).split("//")[0].strip()
    if re.fullmatch(r"[\d.]+", expr):
        return float(expr) if "." in expr else int(expr)
    return "".join(a if a or not b else go_const(file, b) for a, b in re.findall(r'"([^"]*)"|([A-Za-z_]\w*)', expr))


TEN, EVT, MIG = "internal/storage/tenancy.go", "internal/storage/surrealdb_events.go", "internal/storage/migrations/statements.go"


def live(scopes):
    """The product's filter of a search, for a caller with that many read scopes. Newer sources render it in readWhere."""
    src = (REPO / TEN).read_text(encoding="utf-8")
    if "livePredicate" in src:
        return go_const(TEN, "livePredicate")
    for part in ('"type::record($%s[%d])", paramScopes, i', '"org_id = type::record($" + paramOrg + ")", scope', '"valid_to = NONE"', '"["+strings.Join(ids, ", ")+"] CONTAINS scope"'):
        if part not in src:
            raise SystemExit(f"{TEN}: readWhere changed; the benchmark must follow the product source")
    return f"org_id = type::record($__org) AND [{', '.join(f'type::record($__scopes[{i}])' for i in range(scopes))}] CONTAINS scope AND valid_to = NONE"


KNN_EF = go_const(TEN, "knnEF")
HNSW_M, HNSW_EFC = go_const(MIG, "hnswM"), go_const(MIG, "hnswEFC")
W_LEX, W_SEM, FLOOR = (go_const(EVT, n) for n in ("eventsLexicalWeight", "eventsSemanticWeight", "eventsCosineFloor"))
BM25N = go_const(EVT, "bm25Normalised")
EVENTS_ANALYZER = re.search(r"DEFINE ANALYZER OVERWRITE events_analyzer (.+?);", (REPO / MIG).read_text()).group(1)


def cosine_sql(field, param="q"):  # storage.zeroSafeCosine
    return f"(IF vector::magnitude({field}) > 0 THEN vector::similarity::cosine({field}, ${param}) ELSE 0.0 END)"


def hnsw(name, table, dim):  # migrations.hnswIndex
    return f"DEFINE INDEX {name} ON {table} FIELDS embedding HNSW DIMENSION {dim} TYPE F32 DIST COSINE EFC {HNSW_EFC} M {HNSW_M};"


# ---------------------------------------------------------------- ranking
def ranked(scores, depth=DEPTH):
    return sorted(scores, key=lambda x: (-x[1], x[0]))[:depth]


def rrf(*lists):
    s = {}
    for l in lists:
        for r, (i, _) in enumerate(l, 1):
            s[i] = s.get(i, 0) + 1 / (RRF_K + r)
    return ranked(s.items())


def product_fusion(lex, cos):
    """The SearchEvents score: candidates are lexical matches or cosine above the floor."""
    l = dict(lex)
    return ranked([(i, W_LEX * (l.get(i, 0) / (l.get(i, 0) + 1)) + W_SEM * c) for i, c in cos.items() if i in l or c > FLOOR])


# ---------------------------------------------------------------- metrics
def metrics(run, rel):
    """first@1: the top result has the best grade. recall@5 and mrr@10: any grade. ndcg@10: gain 2^grade - 1."""
    r = [x[0] for x in run][:10]
    g = lambda x: 2 ** x - 1
    dcg = sum(g(rel.get(i, 0)) / math.log2(k + 1) for k, i in enumerate(r, 1))
    idcg = sum(g(x) / math.log2(k + 1) for k, x in enumerate(sorted(rel.values(), reverse=True)[:10], 1))
    return [float(bool(r) and rel.get(r[0], 0) == max(rel.values())), len(set(r[:5]) & set(rel)) / len(rel),
            next((1 / k for k, i in enumerate(r, 1) if i in rel), 0.0), dcg / idcg]


def score(runs, queries):
    return {n: np.array([metrics(r, q["relevant"]) for r, q in zip(rs, queries)]) for n, rs in runs.items()}


def paired(a, b):
    """Mean difference a - b, 95% bootstrap interval over queries, two-sided sign-flip permutation p, wins, losses."""
    rng = np.random.default_rng(SEED)
    d = a - b; n = len(d)
    bs = d[rng.integers(0, n, (BOOT, n))].mean(1)
    perm = np.abs((rng.choice([-1, 1], (BOOT, n)) * d).mean(1))
    return dict(diff=float(d.mean()), lo=float(np.percentile(bs, 2.5)), hi=float(np.percentile(bs, 97.5)),
                p=float((1 + (perm >= abs(d.mean()) - 1e-12).sum()) / (BOOT + 1)), wins=int((d > 1e-9).sum()), losses=int((d < -1e-9).sum()))


def holm(rows):
    run = 0
    for rank, r in enumerate(sorted(rows, key=lambda r: r["p"])):
        run = max(run, min(1.0, r["p"] * (len(rows) - rank))); r["p_holm"] = run
    return rows


# ---------------------------------------------------------------- report
def overall_table(M, empty=None):
    rng = np.random.default_rng(SEED)
    L = ["| system | first@1 | R@5 | MRR@10 | nDCG@10 | 95% CI nDCG |" + (" empty |" if empty else ""), "|---" * (7 if empty else 6) + "|"]
    for n, m in M.items():
        v = m.mean(0); k = len(m)
        lo, hi = np.percentile(m[rng.integers(0, k, (BOOT, k)), 3].mean(1), [2.5, 97.5])
        L.append(f"| {n} | {v[0]:.3f} | {v[1]:.3f} | {v[2]:.3f} | {v[3]:.3f} | {lo:.3f}-{hi:.3f} |" + (f" {empty[n]} |" if empty else ""))
    return L


def category_tables(M, queries, systems, key="category"):
    cats = {}
    for i, q in enumerate(queries):
        cats.setdefault(q[key], []).append(i)
    L = []
    for mi, mn in enumerate(METRICS):
        L += [f"\n{mn} per {key}:\n", "| system | " + " | ".join(f"{c} (n={len(x)})" for c, x in cats.items()) + " |", "|---" * (len(cats) + 1) + "|"]
        L += [f"| {n} | " + " | ".join(f"{M[n][x, mi].mean():.2f}" for x in cats.values()) + " |" for n in systems]
    return L


def comparison_table(M, pairs, label=""):
    rows = holm([dict(a=a, b=b, **paired(M[a][:, 3], M[b][:, 3])) for a, b in pairs])
    L = [f"\nPaired comparisons on nDCG@10{label} (A - B, Holm over these {len(rows)}):\n",
         "| A | B | diff | 95% CI | p | p Holm | wins/losses |", "|---" * 7 + "|"]
    L += [f"| {r['a']} | {r['b']} | {r['diff']:+.3f} | {r['lo']:+.3f} to {r['hi']:+.3f} | {r['p']:.4f} | {r['p_holm']:.4f} | {r['wins']}/{r['losses']} |" for r in rows]
    return L, rows


def means(M):
    return {n: dict(zip(METRICS, (round(float(x), 4) for x in m.mean(0)))) for n, m in M.items()}
