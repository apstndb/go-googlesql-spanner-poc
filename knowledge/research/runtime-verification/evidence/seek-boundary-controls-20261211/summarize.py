import json
import sys
from pathlib import Path

data = Path(sys.argv[1])
header, *records = [json.loads(s) for s in data.read_text().splitlines()]
out = []
for r in records:
    if error := r.get("error"):
        raise ValueError((r["id"], r["version"], r["mode"], error))
    row = {key:r[key] for key in ("id","version","mode")}
    if stat := r.get("stats"):
        assert stat["optimizer_version"] == r["version"]
        row.update(rows_scanned=stat.get("rows_scanned"), rows_returned=stat.get("rows_returned"), rows=r.get("rows",[]))
    nodes = {n.get("index",0): n for n in r["plan"]["plan_nodes"]}
    row["scan_description"] = []
    for p in r["paths"]:
        raw = nodes[p["scan_index"]]
        stats = raw.get("execution_stats",{})
        row["scan_description"].append({
            "target":p["scan_target"],"full_scan":p["full_scan"],"size":p["seekable_key_size"],
            "seek":[x["expression"] for x in p["seek_conditions"]],
            "residual":[x["expression"] for x in p["residual_conditions"]],
            "kinds":[x["kind"] for x in p["seek_key_predicates"]],
            "scanned_rows":stats.get("scanned_rows",{}).get("total"),"seek_count":stats.get("Seek Count",{}).get("total"),
            "execution_stats_present":"execution_stats" in raw,
        })
    row["operators"] = sorted({
        n["display_name"] for n in nodes.values() if n.get("kind")=="RELATIONAL"
    })
    out.append(row)
assert len(out)==117
out.sort(key=lambda r:(r["id"],r["version"],r["mode"]))
print(json.dumps({"image":header["image"],"observations":out},ensure_ascii=False,separators=(",",":")))
