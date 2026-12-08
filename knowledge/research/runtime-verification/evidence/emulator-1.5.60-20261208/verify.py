import json
import re
import sys
from pathlib import Path

source, dest = map(Path, sys.argv[1:3])
dest.mkdir(exist_ok=True, parents=True)

def scrub(value):
    value = re.sub(r"(?<=ALTER DATABASE )[a-z][a-z0-9]{25,}(?= SET)", "db", value)
    return re.sub(r', requestID = "[^"]*"$', "", value)

datasets = {}
for file in sorted(source.glob("*.json")):
    data = json.loads(file.read_text())
    if isinstance(data, list):
        for step in data:
            for key in ("sql", "error"):
                if key in step:
                    step[key] = scrub(step[key])
            if "values" in step:
                step["values"] = [scrub(value) for value in step["values"]]
        datasets[file.stem] = {step["name"]: step for step in data}
        assert len(datasets[file.stem]) == len(data)
    (dest / file.name).write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n")

def item(version, workload, step):
    return datasets[f"1.5.{version}-{workload}"][step]

def code(version, workload, step):
    return item(version, workload, step)["code"]

def contains(version, workload, step, expected):
    value = item(version, workload, step)
    assert expected in " ".join(value.get("values", []) + [value.get("error", "")]), value

assert len(datasets) == 10
for workload in ("googlesql", "postgresql", "queues-googlesql", "crash-googlesql", "crash-postgresql"):
    old = datasets[f"1.5.59-{workload}"]
    new = datasets[f"1.5.60-{workload}"]
    for name in old.keys() & new.keys():
        assert old[name].get("sql") == new[name].get("sql"), (workload, name)
    assert old["control"]["code"] == new["control"]["code"] == "OK"
for dialect in ("googlesql", "postgresql"):
    assert code(60, dialect, "isolation") == code(60, dialect, "read_lock") == "OK"
    contains(60, dialect, "database_options", "default_transaction_isolation=repeatable read")
    contains(60, dialect, "database_options", "default_read_lock_mode=optimistic")
    contains(60, dialect, "ddl_after_options", "default_read_lock_mode")
    assert "default_transaction_isolation" not in "".join(item(60, dialect, "ddl_after_options")["values"])
    contains(60, dialect, "cs_options", "exclude_insert:TRUE")
    assert item(60, dialect, "cs_options_after_null").get("values") == ['"retention_period:36h"']
    contains(59, dialect, "cs_options_after_null", "value_capture_type:NEW_ROW")
    assert code(60, dialect, "fk_child") == "OK"
    assert item(60, dialect, "fk_child_after")["values"] == ['"NULL"']
    assert item(59, "crash-" + dialect, "stopped_after_deadline")["error"] == "duplicate_column_default"
    assert code(60, "crash-" + dialect, "duplicate_column_default") == "FailedPrecondition"
    assert code(60, "crash-" + dialect, "control_after_duplicate") == "OK"
for step in ("json_read", "json_read_negative", "json_read_null", "json_read_init"):
    assert item(59, "postgresql", step)["values"] == item(60, "postgresql", step)["values"]
for step in ("json_field", "json_subscript", "json_null_member", "json_init_null", "json_upsert"):
    assert code(59, "googlesql", step) == "InvalidArgument" and code(60, "googlesql", step) == "OK"
assert item(59, "googlesql", "stopped_after_deadline")["error"] == "fk_rule"
contains(60, "googlesql", "fk_rule", "C1=SET NULL")
assert code(60, "googlesql", "fk_not_null") == "InvalidArgument"
assert code(59, "googlesql", "drop_untracked") == "FailedPrecondition" and code(60, "googlesql", "drop_untracked") == "OK"
assert code(59, "googlesql", "cs_synonym") == "OK" and code(60, "googlesql", "cs_synonym") == "FailedPrecondition"
contains(59, "googlesql", "drop_name", "CS_All,CS_Users,CS_Name")
contains(60, "googlesql", "drop_name", "1 Change Stream: CS_Name")
contains(60, "googlesql", "ddl_after_streams", "srename FOR b2")
assert code(60, "postgresql", "vector_index") == "OK"
contains(60, "postgresql", "vector_index_type", "vec_f32:ScaNN")
assert code(59, "postgresql", "vector_bad_length") == code(60, "postgresql", "vector_bad_length") == "InvalidArgument"
for workload in ("queues-googlesql", "postgresql"):
    assert code(59, workload, "queue_receive_unary") == "OK"
    assert code(60, workload, "queue_receive_unary") == "InvalidArgument"
    contains(60, workload, "queue_receive_stream", "dGFzaw==")
    assert code(59, workload, "queue_insert_while_send_disabled") == "OK"
    assert code(60, workload, "queue_insert_while_send_disabled") == "InvalidArgument"
assert len(item(59, "queues-googlesql", "queue_receive_disabled")["values"]) == 2
assert code(60, "queues-googlesql", "queue_receive_disabled") == "OK"
assert not item(60, "queues-googlesql", "queue_receive_disabled").get("values")
for version in (59, 60):
    assert code(version, "queues-googlesql", "queue_receive_reenabled") == "OK"
    contains(version, "queues-googlesql", "queue_receive_reenabled", "aGlkZGVu")
assert code(59, "postgresql", "is_json") == "DeadlineExceeded"
contains(60, "postgresql", "is_json", "JsonIsPredicate")
assert code(60, "postgresql", "final_control") == "OK"

print(f"Verified {len(datasets)} workloads and {sum(len(steps) for steps in datasets.values())} observations.")
