"""Run the December 2026 GoogleSQL cases on a disposable local Omni database."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile


HERE = Path(__file__).resolve().parent
CASES = HERE / "cases.json"
PRODUCER = HERE.parent / "docs-delta-runtime-20261031/producers/module/local.go.txt"
ROOT = HERE.parents[4]
LIFECYCLE = {
    "runtime-start": "OK",
    "create-database": "OK",
    "drop-database": "OK",
    "database-absent": "NotFound",
    "runtime-cleanup": "OK",
}


def compact(record):
    result = {key: record[key] for key in (
        "label", "code", "rows", "rows_inside_rollback", "requires",
        "modified_counts", "rollback_expected", "transaction_committed",
    ) if key in record}
    error = record.get("error")
    if error:
        # The two clients use different wrappers. Keep the first diagnostic
        # line and drop the echoed query and request identifier.
        message = error.partition("desc = ")[2] or error
        message = message.split(", requestID = ", 1)[0].strip('"')
        result["diagnostic"] = re.split(r"\\+n|\n", message, maxsplit=1)[0]
    if "plan" in record:
        nodes = {node.get("index", 0): node for node in record["plan"]["planNodes"]}
        result["conditions"] = [
            {"operator": node["displayName"], "role": link["type"],
             "expression": nodes[link["childIndex"]].get("shortRepresentation", {}).get("description")}
            for node in nodes.values() for link in node.get("childLinks", [])
            if link.get("type") in ("Seek Condition", "Split Range", "Residual Condition")
        ]
    return result


def summarize(records, image):
    labels = [step["label"] for step in json.loads(CASES.read_text())["steps"]]
    expected = ["runtime-start", "identity", "create-database", *labels,
                "drop-database", "database-absent", "runtime-cleanup"]
    if [record["label"] for record in records] != expected or len(set(expected)) != len(expected):
        raise ValueError("incomplete, duplicate or out-of-order probe output")
    by_label = {record["label"]: record for record in records}
    for label, code in LIFECYCLE.items():
        if by_label[label]["code"] != code:
            raise ValueError(f"{label} returned {by_label[label]['code']}, expected {code}")
    identity = by_label["identity"]
    if identity["image"] != image or identity["backend"] != "omni":
        raise ValueError("runtime identity differs from the requested image")
    seed = [{"Id": "1", "Val": "a"}, {"Id": "2", "Val": "b"}]
    for label in ("table.control", "upsert.after-rollback"):
        if by_label[label].get("rows") != seed or by_label[label]["code"] != "OK":
            raise ValueError(f"{label}: unexpected fixture rows")
    return {
        "observed_at": by_label["runtime-cleanup"]["at"], "image": image,
        "platform": identity["platform"], "cases_sha256": hashlib.sha256(CASES.read_bytes()).hexdigest(),
        "lifecycle": {label: by_label[label]["code"] for label in LIFECYCLE},
        "results": [compact(by_label[label]) for label in labels],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("image", help="Omni image reference pinned by sha256 digest")
    args = parser.parse_args()
    if not re.fullmatch(r"us-docker\.pkg\.dev/spanner-omni/images/spanner-omni(:[\w.-]+)?@sha256:[0-9a-f]{64}", args.image):
        parser.error("expected a digest-pinned Spanner Omni image")
    with tempfile.TemporaryDirectory(prefix="spanalyzer-googlesql-") as scratch:
        source = Path(scratch) / "local.go"
        source.write_bytes(PRODUCER.read_bytes())
        process = subprocess.run(
            ["go", "run", str(source), "omni", args.image, str(CASES)],
            cwd=ROOT / "survey", stdout=subprocess.PIPE, check=True, text=True,
        )
    receipt = summarize([json.loads(line) for line in process.stdout.splitlines()], args.image)
    json.dump(receipt, sys.stdout, indent=2)
    print()


if __name__ == "__main__":
    main()
