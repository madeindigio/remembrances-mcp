#!/usr/bin/env python3
"""Build data/short/queries_topic.jsonl from data/short/topics.tsv ONLY. This script never opens the passages.

Each topic line (passage id, topic phrase, ids of sibling topics) gives one query. A fixed seed deals the query styles
out evenly; the style is a mechanical transformation of the topic phrase. Judgements are mechanical too: the passage the
topic was written for gets grade 2, its listed siblings grade 1.
"""
import json, random, re, unicodedata
from pathlib import Path

DATA = Path(__file__).resolve().parents[1] / "data/short"
SEED = 20270103
STOP = set("el la los las un una unos unas de del al a en y o que se por para con sin su sus tras desde no es lo".split())


def strip_accents(s):
    return "".join(c for c in unicodedata.normalize("NFD", s) if not unicodedata.combining(c))


def de(t):
    return re.sub(r"\bde el\b", "del", "de " + t)


def typo(t, r):
    """Swap two inner letters of the longest word."""
    w = max(re.findall(r"\w+", t), key=len)
    i = r.randrange(1, len(w) - 2)
    while w[i] == w[i + 1]:
        i = r.randrange(1, len(w) - 2)
    return t.replace(w, w[:i] + w[i + 1] + w[i] + w[i + 2:], 1)


STYLES = {
    "phrase": lambda t, r: t,
    "question": lambda t, r: f"¿dónde se explica {t}?" if not t.startswith(("los ", "las ")) else f"¿dónde se explican {t}?",
    "chatty": lambda t, r: f"hola, necesito saber algo {de(t)}, ¿me ayudas?",
    "keywords": lambda t, r: " ".join(w for w in strip_accents(t.lower()).split() if w not in STOP),
    "typo": typo,
}


def main():
    r = random.Random(SEED)
    rows = [l.rstrip("\n").split("\t") for l in open(DATA / "topics.tsv", encoding="utf-8")]
    styles = [list(STYLES)[i % len(STYLES)] for i in range(len(rows))]
    r.shuffle(styles)
    out = []
    for i, (row, style) in enumerate(zip(rows, styles), 1):
        rel = {row[0]: 2} | ({s: 1 for s in row[2].split(",")} if len(row) > 2 and row[2] else {})
        out.append(dict(id=f"t{i:03d}", category=style, query=STYLES[style](row[1], r), relevant=rel))
    (DATA / "queries_topic.jsonl").write_text("".join(json.dumps(x, ensure_ascii=False) + "\n" for x in out))
    print(len(out), "queries")


if __name__ == "__main__":
    main()
