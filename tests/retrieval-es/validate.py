#!/usr/bin/env python3
"""Check the data without running any search: hashes, generators, references, offsets. Needs only the standard library.

    python3 validate.py            # exit 1 on the first class of problems found
    python3 validate.py --freeze   # rewrite data/FROZEN.sha256 (only before looking at any result)
"""
import hashlib, json, subprocess, sys, tempfile, shutil
from pathlib import Path

ROOT = Path(__file__).resolve().parent
DATA, FROZEN = ROOT / "data", ROOT / "data/FROZEN.sha256"
PREDICATES = set("""works_for manages advises replaces due_on supplies signed affects causes located_in approved costs uses maintains rents owns describes
wrote reviewed part_of pays_for founded founded_on child_of sends_data_to scheduled_for teaches requires status damages acquired prohibits includes requested hosts
manufactures attends repairs won reports_to opposed ended_on""".split())
TYPES = set("person organization place product system project document incident event date amount".split())
bad = []


def check(ok, msg):
    if not ok:
        bad.append(msg)


def jsonl(p):
    return [json.loads(l) for l in open(DATA / p, encoding="utf-8")]


def frozen_files():
    return sorted([p for p in DATA.rglob("*") if p.is_file() and p != FROZEN] + list((ROOT / "generators").glob("*.py")))


def digest(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()


def main():
    if "--freeze" in sys.argv:
        FROZEN.write_text("".join(f"{digest(p)}  {p.relative_to(ROOT)}\n" for p in frozen_files())); print("frozen", len(frozen_files()), "files"); return
    want = dict(reversed(l.split()) for l in FROZEN.read_text().splitlines()); have = {str(p.relative_to(ROOT)): digest(p) for p in frozen_files()}
    for f in sorted(want.keys() | have.keys()):
        check(want.get(f) == have.get(f), f"hash: {f} differs from data/FROZEN.sha256")

    # The generated files are what the generators produce.
    with tempfile.TemporaryDirectory() as tmp:
        shutil.copytree(ROOT, Path(tmp) / "b", ignore=shutil.ignore_patterns("results", "__pycache__"))
        for g, outs in (("make_topic_queries", ["short/queries_topic.jsonl"]), ("make_long_docs", ["long/docs.jsonl", "long/queries.jsonl"]), ("make_extraction", ["extraction/docs.jsonl"])):
            subprocess.run([sys.executable, f"{tmp}/b/generators/{g}.py"], check=True, stdout=subprocess.DEVNULL)
            for o in outs:
                check((Path(tmp) / "b/data" / o).read_bytes() == (DATA / o).read_bytes(), f"generator: {o} is not what {g}.py writes")

    # Retrieval sets.
    passages = {d["id"] for d in jsonl("short/passages.jsonl")}; longs = {d["id"]: d for d in jsonl("long/docs.jsonl")}
    check(len(passages) == 140 and 30 <= len(longs) <= 40, "corpus sizes")
    for f, ids in (("short/queries_author.jsonl", passages), ("short/queries_topic.jsonl", passages), ("long/queries.jsonl", set(longs))):
        qs = jsonl(f); check(len({q["id"] for q in qs}) == len(qs), f"{f}: duplicate ids")
        for q in qs:
            check(q["relevant"] and set(q["relevant"]) <= ids and max(q["relevant"].values()) == 2, f"{f}: {q['id']}: judgements")
            if "answer" in q:
                a = q["answer"]; check(longs[a["doc"]]["text"][a["start"]:a["end"]] == a["text"], f"{f}: {q['id']}: answer offsets")
    for d in longs.values():
        check(1500 <= len(d["text"].split()) <= 6000, f"long/docs.jsonl: {d['id']}: word count")

    # Extraction set: offsets are Unicode code points, end exclusive.
    docs = jsonl("extraction/docs.jsonl"); quotes = mentions = 0
    check(30 <= len(docs) <= 50, "extraction: document count")
    for d in docs:
        names = {e["name"] for e in d["entities"]}; t = d["text"]
        check(len(names) == len(d["entities"]), f"extraction: {d['id']}: duplicate entity")
        for e in d["entities"]:
            check(e["type"] in TYPES and e["mentions"], f"extraction: {d['id']}: {e['name']}: type or mentions")
            for a in e["aliases"]:
                check(a in t, f"extraction: {d['id']}: alias {a!r} not in text")
            for m in e["mentions"]:
                mentions += 1; check(t[m["start"]:m["end"]] == m["text"], f"extraction: {d['id']}: mention offsets of {e['name']}")
        for r in d["relations"]:
            q = r["evidence"]; quotes += 1
            check(t[q["start"]:q["end"]] == q["text"] and q["text"], f"extraction: {d['id']}: quote offsets {q['text']!r}")
            check({r["subject"], r["object"]} <= names and r["predicate"] in PREDICATES, f"extraction: {d['id']}: {r['subject']} {r['predicate']} {r['object']}")
        pos = {(r["subject"], r["predicate"], r["object"]) for r in d["relations"]}
        for r in d["must_not_extract"]:
            check((r["subject"], r["predicate"], r["object"]) not in pos and r["predicate"] in PREDICATES, f"extraction: {d['id']}: trap is also a relation")
    size = sum(p.stat().st_size for p in ROOT.rglob("*") if p.is_file() and "results/raw" not in str(p) and "__pycache__" not in str(p))
    check(size < 3_000_000, f"the directory holds {size} bytes, more than 3 MB")
    if bad:
        print("\n".join("INVALID " + b for b in bad)); sys.exit(1)
    print(f"data valid: {len(want)} frozen files, {len(docs)} extraction documents, {quotes} quotes and {mentions} mentions match their offsets, {size} bytes in total")


if __name__ == "__main__":
    main()
