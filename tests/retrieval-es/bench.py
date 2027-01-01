#!/usr/bin/env python3
"""Run one step against the engine started by run.sh, or build the report. See README.md.

    bench.py list [suite...]   print the steps, one per line
    bench.py batch <file>      run steps from a list, removing each one when done, until BATCH_SECONDS have passed
    bench.py report            write results/RESULTS.md and results/summary.json from the stored parts
"""
import hashlib, json, os, platform, sys, time
import numpy as np
from esbench import common, long, permissions, scale, short
from esbench.embed import models

OUT = common.ROOT / "results"; RAW = OUT / "raw"
SUITES = ["permissions", "short", "long", "scale"]
FILLER = int(os.environ.get("FILLER", "20000"))
FROZEN = hashlib.sha256((common.DATA / "FROZEN.sha256").read_bytes()).hexdigest()
path = lambda step: RAW / (step.replace(":", "__").replace(" ", "_") + ".json")


def steps(ms, suites):
    plain = [m for m in ms if m != "nomic_prefixed"]; U = []
    if "permissions" in suites: U += ["permissions"]
    if "short" in suites: U += ["short"]
    if "long" in suites: U += [f"embed:{m}:long" for m in plain] + ["long"]
    if "scale" in suites:
        U += [f"embed:{m}:{i}" for m in plain for i in range(0, FILLER, scale.STEP)] + scale.units(ms, FILLER)
    return U


def meta(ms):
    return dict(date=time.strftime("%Y-%m-%d"), engine=common.engine_version(), image=os.environ.get("IMAGE", ""), image_digest=os.environ.get("IMAGE_DIGEST", ""),
                models={n: m.info() for n, m in ms.items()}, frozen_sha256=FROZEN, seed=common.SEED, filler=FILLER,
                hnsw=dict(M=common.HNSW_M, EFC=common.HNSW_EFC, ef=common.KNN_EF), python=platform.python_version(), numpy=np.__version__)


def run_step(step):
    ms = models(); t = time.time(); suite, *rest = step.split(":"); part = None
    if suite == "embed":
        m, what = rest
        long.warm(ms[m]) if what == "long" else ms[m].docs(scale.filler(FILLER)[int(what):int(what) + scale.STEP])
    elif suite == "scale":
        part = scale.run_unit(ms, FILLER, step)
    elif suite == "permissions":
        L, S, leaks = permissions.run(ms); part = dict(lines=L, summary=S, leaks=leaks)
    else:
        L, S = {"short": short, "long": long}[suite].run(ms); part = dict(lines=L, summary=S)
    if part is not None:
        RAW.mkdir(parents=True, exist_ok=True)
        path(step).write_text(json.dumps(dict(step=step, meta=meta(ms), part=part), ensure_ascii=False), encoding="utf-8")
    common.log(f"{step}: {time.time() - t:.0f} s")
    return fail(part["leaks"]) if suite == "permissions" else 0


def fail(leaks):
    for x in leaks[:20]:
        print("PERMISSION FAILURE", json.dumps(x, ensure_ascii=False), file=sys.stderr)
    return 3 if leaks else 0


def batch(file):
    end = time.time() + float(os.environ.get("BATCH_SECONDS", "120"))
    while time.time() < end and (todo := open(file).read().split("\n", 1))[0]:
        if rc := run_step(todo[0]):
            return rc
        with open(file, "w") as f:
            f.write(todo[1] if len(todo) > 1 else "")
    return 0


def report():
    got = [json.loads(p.read_text(encoding="utf-8")) for p in sorted(RAW.glob("*.json"))]
    got = [g for g in got if g["meta"]["frozen_sha256"] == FROZEN]  # parts from other data are never mixed in
    if not got:
        sys.exit("no stored parts for the current data")
    key = lambda g: json.dumps({k: v for k, v in g["meta"].items() if k not in ("date", "filler")}, sort_keys=True)
    if len({key(g) for g in got}) > 1:
        sys.exit("the stored parts come from different engines or models: delete results/raw and run again")
    parts = {g["step"]: g["part"] for g in got}; mt = max((g["meta"] for g in got), key=lambda m: m["filler"])
    L = ["# Results\n", "Written by `bench.py`; do not edit. Definitions and limits are in the README.\n",
         f"Date {mt['date']}. Engine {mt['engine']} (`{mt['image']}`, {mt['image_digest']}). Python {mt['python']}, numpy {mt['numpy']}. Seed {mt['seed']}. Frozen data {FROZEN[:16]}.\n",
         "| model | back end | tag or file | quantisation | digest |", "|---|---|---|---|---|"]
    L += [f"| {n} | {i['backend']} | {i['model']} | {i['quantization']} | {i['digest']} |" for n, i in mt["models"].items()]
    if "nomic_q4" not in mt["models"]:
        L.append("\n**nomic Q4_K_M: not measured** (no GGUF file or no llama-server; see README).")
    S = dict(meta=mt)
    for s in ("short", "long", "scale", "permissions"):
        if s == "scale" and any(u.startswith("scale:") for u in parts):
            l, S[s] = scale.report({u: p for u, p in parts.items() if u.startswith("scale:")}); L += l
        elif s in parts:
            L += parts[s]["lines"]; S[s] = parts[s]["summary"]
        else:
            L.append(f"\n## {s}: not run")
    (OUT / "RESULTS.md").write_text("\n".join(L) + "\n", encoding="utf-8")
    (OUT / "summary.json").write_text(json.dumps(S, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    common.log("wrote results/RESULTS.md and results/summary.json")
    return fail(parts.get("permissions", {}).get("leaks", []))


def main():
    a = sys.argv[1:]
    if a and a[0] == "list":
        bad = set(a[1:]) - set(SUITES)
        if bad:
            sys.exit(f"unknown suite: {', '.join(bad)}")
        print("\n".join(steps(models(), a[1:] or SUITES)))
    else:
        sys.exit(report() if a == ["report"] else batch(a[1]))


if __name__ == "__main__":
    main()
