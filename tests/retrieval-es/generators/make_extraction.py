#!/usr/bin/env python3
"""Build data/extraction/docs.jsonl from extraction_spec.py, computing every offset."""
import json
from pathlib import Path
from extraction_spec import DOCS

OUT = Path(__file__).resolve().parents[1] / "data/extraction/docs.jsonl"


def span(text, s, where):
    if s not in text:
        raise SystemExit(f"{where}: {s!r} is not in the text")
    at = text.index(s)
    return dict(text=s, start=at, end=at + len(s))


rows = []
for n, (text, ents, rels, traps) in enumerate(DOCS, 1):
    did = f"x{n:02d}"
    entities = [dict(type=t, name=name, aliases=al,
                     mentions=[span(text, m, did) for m in dict.fromkeys([name] * (name in text) + al)]) for t, name, al in ents]
    rows.append(dict(id=did, text=text, entities=entities,
                     relations=[dict(subject=s, predicate=p, object=o, evidence=span(text, q, did)) for s, p, o, q in rels],
                     must_not_extract=[dict(subject=s, predicate=p, object=o, reason=why) for s, p, o, why in traps]))
OUT.write_text("".join(json.dumps(x, ensure_ascii=False) + "\n" for x in rows))
print(len(rows), "documents,", sum(len(r["entities"]) for r in rows), "entities,", sum(len(r["relations"]) for r in rows),
      "relations,", sum(len(r["must_not_extract"]) for r in rows), "traps")
