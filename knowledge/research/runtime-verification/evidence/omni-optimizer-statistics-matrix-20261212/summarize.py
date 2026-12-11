"""Project the two repeated captures per phase to a version × case matrix."""
from collections import Counter
import csv
from hashlib import sha256
import json
from pathlib import Path
import sys

root = Path(__file__).parent
phases = ("before", "pinned")


def read(path):
    return json.loads(path.read_text())


def shape(capture):
    nodes = [{k: v for k, v in n.items() if k != "executionStats"} for n in capture["plan"]["planNodes"]]
    return sha256(json.dumps(nodes, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def scan_targets(capture):
    return [
        [n["metadata"]["scan_type"], n["metadata"]["scan_target"]]
        for n in capture["plan"]["planNodes"]
        if n.get("metadata", {}).get("scan_type") not in (None, "BatchScan")
    ]


def join_ops(capture):
    return [
        [n["displayName"], n.get("metadata", {}).get("join_type")]
        for n in capture["plan"]["planNodes"]
        if n.get("kind") == "RELATIONAL" and any(word in n["displayName"] for word in ("Join", "Apply"))
    ]


def cell(shot, version, package):
    if shot.get("error"):
        return {"error": shot["error"]}
    profile = shot["profile"]
    assert profile["effective_optimizer_version"] == str(version)
    assert profile["effective_statistics_package"] == package, (shot["case"], version, package, profile["effective_statistics_package"])
    return {
        "plan_sha256": shape(shot["plan"]),
        "profile_plan_sha256": shape(profile),
        "profile_rows_scanned": profile["rows_scanned"],
        "result_rows": profile["rows"],
        "result_multiset_sha256": profile["row_multiset_sha256"],
        "scan_targets": scan_targets(shot["plan"]),
        "profile_scan_targets": scan_targets(profile),
        "join_operators": join_ops(shot["plan"]),
    }


def build(cohort):
    folder = root / cohort
    fixture = read(folder / "fixture.json")["cases"]
    advertised = read(folder / "optimizer-versions.json")
    versions = [entry["version"] for entry in advertised]
    package = read(folder / "analyze.json")["package"]
    assert package.startswith("analyze_") and package not in read(folder / "packages-before.json")
    cells = {}
    for version in versions:
        cells[version] = {
            phase: [read(folder / f"{phase}-v{version}-{r}.json") for r in (1, 2)]
            for phase in phases
        }
    result = []
    for i, case in enumerate(fixture):
        aggregate = {}
        for v, captures in cells.items():
            pairs = {}
            for phase, repeats in captures.items():
                assert all(len(rs) == len(fixture) and rs[i]["case"] == case for rs in repeats)
                expected_package = package if phase == "pinned" else ""
                pairs[phase] = [cell(rs[i], v, expected_package) for rs in repeats]
            b, p = (pairs[phase][0] for phase in phases)
            err = any(r.get("error") for rs in pairs.values() for r in rs)
            stable = not err and all(phase[0] == phase[1] for phase in pairs.values())
            if not err:
                assert all(x["result_multiset_sha256"] == b["result_multiset_sha256"] for r in pairs.values() for x in r), (cohort, case, v, "result drift")
            aggregate[v] = {
                "before": b,
                "pinned": p,
                "errors": [x["error"] for r in pairs.values() for x in r if x.get("error")],
                "stable": stable,
                "repeats": pairs if not stable else None,
                "plan_changed": None if err else b["plan_sha256"] != p["plan_sha256"],
                "profile_plan_changed": None if err else b["profile_plan_sha256"] != p["profile_plan_sha256"],
                "scans_changed": None if err else b["profile_rows_scanned"] != p["profile_rows_scanned"],
                "access_changed": None if err else b["scan_targets"] != p["scan_targets"],
                "join_changed": None if err else b["join_operators"] != p["join_operators"],
            }
        result.append({**case, "versions": aggregate})
    return {"cohort": cohort, "runtime": read(folder / "runtime.json"), "versions": advertised,
            "analyze": read(folder/"analyze.json"), "cases": result}


def fmt(n):
    return "omitted" if n is None else f"{int(n):,}"


def display(trial):
    if trial["errors"]:
        return "error"
    before, after = [trial[p]["profile_rows_scanned"] for p in phases]
    rows = f"{fmt(before)} → {fmt(after)}" if before != after else fmt(before)
    if trial["plan_changed"]:
        rows = f"**{rows}**"
    return rows + (" ⚠" if not trial["stable"] else "")


cohorts = [build(n) for n in ("existing","competing-indexes")]
versions = [x["version"] for x in cohorts[0]["versions"]]
assert all([x["version"] for x in c["versions"]] == versions for c in cohorts)
cases = [(group["cohort"], c) for group in cohorts for c in group["cases"]]
for v in versions:
    cols = [c["versions"][v] for _, c in cases]
    print(v, len(cols), "PLAN changes", sum(t["plan_changed"] is True for t in cols),
          "scan changes", sum(t["scans_changed"] is True for t in cols),
          "unstable", sum(not t["stable"] for t in cols),
          "errors", sum(bool(t["errors"]) for t in cols))
for _, c in cases:
    cells17 = [c["versions"][v] for v in versions]
    if any(t["plan_changed"] or t["scans_changed"] or not t["stable"] for t in cells17):
        print(c["family"],c["name"]," | ".join(display(t) for t in cells17))

overall = {"source_commit": (root/"source-head.txt").read_text().strip(), "cohorts": cohorts}
(root/"observations.json").write_text(json.dumps(overall,indent=2)+"\n")
with (root/"matrix.csv").open("w",newline="") as f:
    out = csv.writer(f)
    out.writerow(["cohort","family","case","optimizer_version","before_rows_scanned","analyzed_rows_scanned",
                  "plan_changed","profile_plan_changed","physical_scan_targets_changed","join_changed",
                  "stable","before_physical_scans","analyzed_physical_scans","before_joins","analyzed_joins",
                  "before_result_rows","analyzed_result_rows","error"])
    for cohort,c in cases:
        for version,t in c["versions"].items():
            b,p = (t[phase] for phase in phases)
            project = lambda x: json.dumps(x, separators=(",", ":")) if x is not None else ""
            out.writerow([cohort,c["family"],c["name"],version,b.get("profile_rows_scanned"),p.get("profile_rows_scanned"),
                          t["plan_changed"],t["profile_plan_changed"],t["access_changed"],t["join_changed"],
                          t["stable"],project(b.get("scan_targets")),project(p.get("scan_targets")),
                          project(b.get("join_operators")),project(p.get("join_operators")),
                          b.get("result_rows"),p.get("result_rows"),"; ".join(t["errors"])])

lines = [
    "# Omni optimizer version and ANALYZE matrix",
    "",
    "Cells show PROFILE rows scanned. A single number means the two phases had",
    "equal counts. An arrow shows before ANALYZE → explicit generated statistics.",
    "Bold cells had a structural PLAN change. A warning marks unstable repeats.",
    "Each successful cell uses the requested optimizer version and confirms",
    "the selected statistics package from PROFILE.",
    "",
    "| Case | " + " | ".join(f"v{v}" for v in versions) + " |",
    "| " + " | ".join("---" for _ in range(1 + len(versions))) + " |",
]
for cohort,c in cases:
    lines.append("| " + f'{c["family"]}/{c["name"]}' + " | " + " | ".join(display(c["versions"][v]) for v in versions) + " |")
(root/"MATRIX.md").write_text("\n".join(lines)+"\n")
