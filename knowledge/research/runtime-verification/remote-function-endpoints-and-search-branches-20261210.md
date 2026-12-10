---
type: Research Note
title: Remote Function endpoints and full-text search across indexes
description: Two-dialect comparison of remote endpoint DDL, query plans, loopback execution, and full-text OR and AND with separate or combined search indexes.
tags: [managed-spanner, spanner-omni, emulator, remote-functions, full-text-search, query-plan]
status: draft
sources:
  - id: mirror
    resource: https://github.com/apstndb/spanner-docs-mirror/commit/470cef550b775713820296ca5f39b84b1a8e3bcc
    title: Documentation changes for Remote Functions and full-text OR
  - id: remote-functions
    resource: https://docs.cloud.google.com/spanner/docs/cloud-run-remote-function
    title: Remote Functions
  - id: full-text
    resource: https://docs.cloud.google.com/spanner/docs/full-text-search/query-overview
    title: Full-text search query requirements
  - id: observations
    resource: evidence/remote-fts-20261210/receipt.json
    title: Runtime identities and captured results
---

# Remote Function endpoints and full-text search across indexes

On December 10, 2026 JST, this probe compared GoogleSQL and PostgreSQL
across managed Spanner, Spanner Omni `2026.r4-lts.3` and `2026.r6`, and
Cloud Spanner Emulator `1.5.60`. Each engine-and-dialect pair used a fresh
database. Both managed databases were dropped and subsequent
`GetDatabase` calls returned `NotFound`.
[Documentation change](https://github.com/apstndb/spanner-docs-mirror/commit/470cef550b775713820296ca5f39b84b1a8e3bcc)

## Remote Functions

The probe created separate functions with a scalar `endpoint`, one- and
two-element `endpoints` arrays, both options, or neither option.
The two-element array listed endpoint B before endpoint A.
Each function declared `max_batching_rows=10`.
For accepted declarations, the probe read `GetDatabaseDdl` and requested
PLAN for literal inputs and for inputs from a two-row `UNNEST`.

| Runtime | Remote Function DDL | `GetDatabaseDdl` | PLAN |
| --- | --- | --- | --- |
| Managed Spanner, both dialects | Scalar `endpoint` and both array lengths accepted | Preserved the option and endpoint order | Named TVF for all six queries per dialect |
| Omni `2026.r4-lts.3`, GoogleSQL | Same as managed | Same as managed | Named TVF for all six queries |
| Omni `2026.r4-lts.3`, PostgreSQL | All five declarations rejected `LANGUAGE REMOTE` with `InvalidArgument` | No function created | No function created |
| Omni `2026.r6`, both dialects | Same as managed | Same as managed | `Internal` with an empty description for all six queries per dialect |
| Emulator `1.5.60`, GoogleSQL | Scalar `endpoint` accepted. Both arrays rejected with `InvalidArgument` | Exported `endpoint` but omitted `NOT DETERMINISTIC` | Result metadata without a `QueryPlan` |
| Emulator `1.5.60`, PostgreSQL | Scalar `endpoint` accepted. Both arrays rejected with `InvalidArgument` | `FailedPrecondition` with `Spanner type <> is not supported.` | Result metadata without a `QueryPlan` |

Managed, Omni r6, and Omni LTS.3 GoogleSQL rejected declarations with
both options or neither with `FailedPrecondition`. Emulator rejected both
declarations with `InvalidArgument`. It reported an invalid `endpoints` option when both
were present and a missing `endpoint` when neither was present.
[Emulator option validation](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/v1.5.60/backend/schema/updater/sql_expression_validators.cc#L532-L562) · [Required endpoint check](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/v1.5.60/backend/schema/validators/udf_validator.cc#L211-L217)

On LTS.3 PostgreSQL, the DDL error identified `remote` as an unsupported
value for `language`, before the endpoint options could be compared.

The successful Remote Function plans had 11 nodes for literal inputs and
13 for row inputs. The relational `TVF` names the function and consumes a
`Unit Relation` or `Array Unnest` through `Compute`. The r6 errors extend
the [previous optimizer-version replay](omni-r6-integration-20261202.md)
to array endpoints and PostgreSQL.

With the Emulator routed to a loopback stub, the scalar function returned
`3` for the literal call and `3` and `4` for the row-value query. The stub
recorded three single-call `POST` requests per dialect carrying the expected
`_spanner_endpoint`.

The managed and Omni tests stopped at PLAN. The endpoint URLs were fixture
values. Authentication, HTTPS execution, and failover on those engines
remain untested.

## Full-text search

The four rows have IDs 1 through 4. The title search for `alpha` matches
IDs 1 and 3, and the studio search for `beta` matches IDs 2 and 3.
All queries order by ID. The first layout uses one search index per token
column. In the second layout the probe creates a combined search index,
then drops both separate indexes before querying again.

| Runtime, both dialects | Separate indexes, `OR` | Separate indexes, `AND` | Combined index only, `OR` / `AND` |
| --- | --- | --- | --- |
| Managed Spanner and Omni `2026.r6` | `[1, 2, 3]`, two index scans | `InvalidArgument` | `[1, 2, 3]` / `[3]`, one index scan each |
| Omni `2026.r4-lts.3` | `InvalidArgument` | `InvalidArgument` | `[1, 2, 3]` / `[3]`, one index scan each |
| Emulator `1.5.60` | `[1, 2, 3]`, no plan | `[3]`, no plan | `[1, 2, 3]` / `[3]`, no plans |

Both single-predicate controls returned the expected IDs on every runtime.
The managed and Omni plans for these controls used the matching individual
search index. Each rejection in the table occurred in both PLAN and normal
execution. Adding the combined index made both predicates eligible on LTS.

With separate search indexes, the successful `OR` plans have 37 nodes.
Two `SearchIndexScan` nodes read `rf_title_idx` and `rf_studio_idx` under a
`Union All`. A `Sort` and stream `Aggregate` by ID above the union
deduplicate ID 3. With the combined index, each plan has 25 nodes, one
`SearchIndexScan` on `rf_combined_idx`, and no `Union All`.

On Emulator `1.5.60`, all six search PLAN-mode requests and both
Remote Function PLAN-mode requests per dialect succeeded and returned
metadata without a `QueryPlan`. The Go client's `AnalyzeQuery` helper
surfaces this as `Internal: query plan unavailable`.
The result rows leave the Emulator's physical access path undetermined.
[Emulator PLAN and PROFILE behavior](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/v1.5.60/README.md#features-and-limitations)

## Replay and raw captures

The [probe](evidence/remote-fts-20261210/probe.go.txt) contains all SQL for
both dialects. The [receipt](evidence/remote-fts-20261210/receipt.json)
lists the runtimes and raw JSONL captures. Entries record the exact SQL,
status, errors, returned IDs, relevant admin DDL, and complete PLAN
protobuf JSON where present. The probe used each engine's default
optimizer settings, so the comparison does not isolate optimizer version.
PLAN requests used the Spanner Go client. For search queries, a separate
normal execution captured result IDs.

From the repository's `tools/` module, build the probe in a temporary
directory. Set `evidence_dir` to the absolute evidence directory and
`scratch_dir` to an existing temporary directory.

```sh
cp "$evidence_dir/probe.go.txt" "$scratch_dir/probe.go"
cp "$evidence_dir/emulator-stub.go.txt" "$scratch_dir/emulator-stub.go"
go build -o "$scratch_dir/probe" "$scratch_dir/probe.go"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
  -o "$scratch_dir/emulator-stub" "$scratch_dir/emulator-stub.go"
```

Run each command with `dialect` set to `googlesql` or `postgresql`.
The emulator stub runs inside the emulator container. Its only route
accepts the fixture endpoint marker and sums the supplied integers.
No network access to the named URL is required.

```sh
DOCKER_DEFAULT_PLATFORM=linux/amd64 "$scratch_dir/probe" \
  --backend emulator --dialect "$dialect" \
  --emulator-stub "$scratch_dir/emulator-stub"
DOCKER_DEFAULT_PLATFORM=linux/arm64 "$scratch_dir/probe" \
  --backend omni-r6 --dialect "$dialect"
DOCKER_DEFAULT_PLATFORM=linux/arm64 "$scratch_dir/probe" \
  --backend omni-lts --dialect "$dialect"
env -u SPANNER_EMULATOR_HOST "$scratch_dir/probe" \
  --backend managed --dialect "$dialect" --instance "$managed_instance" \
  --ownership "$scratch_dir/managed-$dialect.owned"
```

The managed command requires an existing test instance. Each invocation
creates one database with a fresh ID, stores ownership locally, and drops
that database before confirming `NotFound`. Replaying managed and Omni
Remote Functions uses PLAN mode and does not call the fixture endpoints.

## Omni 2026.r6.1 follow-up

The December 10, 2026 JST replay reused the same SQL, seed rows, and
default optimizer settings on Omni `2026.r6.1` (`linux/arm64`).
The two dialects each produced 35 observations. Their statuses, DDL,
result rows, and PLAN JSON matched the corresponding r6 captures.
[Run receipt](evidence/omni-r61-remote-fts-20261210/receipt.json)

| Case, both dialects | r6.1 observation |
| --- | --- |
| Scalar `endpoint` and one- or two-element `endpoints` | The three declarations succeeded and round-tripped through `GetDatabaseDdl`. The two-element array preserved B-before-A order. |
| Both endpoint options, or neither | `FailedPrecondition` for both declarations |
| Remote Function PLAN | All six requests per dialect returned `Internal` with an empty description. The probe stopped at PLAN. |
| Separate search indexes, `OR` | `[1, 2, 3]`. Two `SearchIndexScan` nodes with `Union All` and ID deduplication. |
| Separate search indexes, `AND` | `InvalidArgument` at PLAN and normal execution |
| Combined search index, `OR` / `AND` | `[1, 2, 3]` / `[3]`. One `SearchIndexScan` per query. |

All ten successful search PLANs, including the two single-predicate
controls per dialect, are identical as JSON objects to the corresponding
managed Spanner PLANs. [GoogleSQL capture](evidence/omni-r61-remote-fts-20261210/omni-r6.1-googlesql.jsonl) ·
[PostgreSQL capture](evidence/omni-r61-remote-fts-20261210/omni-r6.1-postgresql.jsonl)

To replay, apply the [image patch](evidence/omni-r61-remote-fts-20261210/probe-image.patch)
to the copy of `probe.go` from the preceding section before building.
For each dialect, run the same `linux/arm64` Omni command with
`--backend omni-r6.1`. The patch only updates the pinned image and its
backend selector.
