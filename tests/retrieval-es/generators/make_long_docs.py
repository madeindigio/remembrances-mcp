#!/usr/bin/env python3
"""Build data/long/docs.jsonl and data/long/queries.jsonl from long_spec.py. Deterministic (fixed seed).

    python3 generators/make_long_docs.py            # rewrites both files
"""
import json, random, re
from pathlib import Path
from long_spec import GENERIC, GROUPS, MONTHS, PLACES, ROLES

OUT = Path(__file__).resolve().parents[1] / "data/long"
SEED = 20270102
POSITIONS = {"early": 0.12, "middle": 0.5, "late": 0.88}


def fix(s):
    s = re.sub(r"\b([Dd])e el\b", r"\1el", s)
    s = re.sub(r"\b([Aa]) el\b", r"\1l", s)
    return s[0].upper() + s[1:]


def sentence(r, tpl, terms):
    t, t2 = r.sample(terms, 2)
    return fix(tpl.format(t=t, t2=t2, rol=r.choice(ROLES), lugar=r.choice(PLACES), mes=r.choice(MONTHS)))


def sentence_stream(r, bank, terms):
    """Every template once in random order, then again with other fillers; never the same sentence twice."""
    seen = set()
    while True:
        order = bank + GENERIC
        r.shuffle(order)
        for tpl in order:
            for _ in range(20):
                s = sentence(r, tpl, terms)
                if s not in seen:
                    break
            else:
                continue
            seen.add(s)
            yield s


def main():
    r = random.Random(SEED)
    docs, queries, n = [], [], 0
    total = sum(len(g["docs"]) for g in GROUPS.values())
    targets = [round(1550 + (5600 - 1550) * (i / (total - 1)) ** 1.6) for i in range(total)]  # words, 1.5k to 5.6k
    r.shuffle(targets)
    for gname, g in GROUPS.items():
        for d in g["docs"]:
            did = f"L{n + 1:02d}"
            stream = sentence_stream(r, list(g["bank"]), d["terms"])
            body, words = [], 0
            while words < targets[n]:
                body.append(next(stream)); words += len(body[-1].split())
            names = list(POSITIONS)
            placed = [(d["facts"][0], names[n % 3], "buried"), (d["facts"][1], names[(n + 1) % 3], "buried"),
                      (d["twin"], names[(n + 2) % 3], "context")]
            marks = {min(len(body) - 2, int(POSITIONS[p] * len(body))): text for (text, _), p, _ in placed}
            out = []
            for i, s in enumerate(body):
                out.append(s)
                if i in marks:
                    out.append(marks[i])
            # Paragraphs of 4 to 7 sentences, sections of 3 to 5 paragraphs.
            paras, i = [], 0
            while i < len(out):
                k = r.randint(4, 7); paras.append(" ".join(out[i:i + k])); i += k
            text = [fix(g["title"].format(s=d["s"])), g["intro"].format(s=d["s"])]
            i = sec = 0
            while i < len(paras):
                sec += 1; k = r.randint(3, 5)
                text.append(fix(f"{sec}. {fix(d['terms'][(sec - 1) % len(d['terms'])])}"))
                text += paras[i:i + k]; i += k
            full = re.sub(r"\b([Aa]) el\b", r"\1l", re.sub(r"\b([Dd])e el\b", r"\1el", "\n\n".join(text)))
            docs.append(dict(id=did, kind=gname, words=len(full.split()), text=full))
            for (ans, q), pos, cat in placed:
                at = full.index(ans)
                assert full.count(ans) == 1, (did, ans)
                queries.append(dict(category=cat, position=pos, query=q, relevant={did: 2},
                                    answer=dict(doc=did, start=at, end=at + len(ans), text=ans)))
            queries.append(dict(category="overview", position="whole", query=d["overview"], relevant={did: 2}))
            n += 1
    queries.sort(key=lambda q: ["buried", "context", "overview"].index(q["category"]))
    for i, q in enumerate(queries, 1):
        q_id = dict(id=f"lq{i:03d}"); q_id.update(q); queries[i - 1] = q_id
    OUT.mkdir(parents=True, exist_ok=True)
    for name, rows in (("docs", docs), ("queries", queries)):
        (OUT / f"{name}.jsonl").write_text("".join(json.dumps(x, ensure_ascii=False) + "\n" for x in rows))
    w = [d["words"] for d in docs]
    print(f"{len(docs)} documents, {min(w)}-{max(w)} words (total {sum(w)}), {len(queries)} queries")


if __name__ == "__main__":
    main()
