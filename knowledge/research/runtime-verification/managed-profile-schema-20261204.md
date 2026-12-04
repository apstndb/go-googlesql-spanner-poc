---
type: Research Note
title: Managed and Omni PROFILE and CommitStats across three index layouts
description: A 1,000-row GoogleSQL replay compares read scans and single-statement write costs for no index, a regular index, and a covering index.
tags: [managed-spanner, spanner-omni, profile, mutation-count, secondary-index]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-schema-20261204/observations.json
    title: Managed samples and metrics extracted from the retained Omni reports
  - id: implementation
    resource: https://github.com/apstndb/spanalyzer/pull/159
    title: Seeded workload comparison across two DDL schemas
  - id: profile-stats
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/ResultSetStats
    title: Spanner ResultSetStats
  - id: commit-stats
    resource: https://docs.cloud.google.com/spanner/docs/commit-statistics
    title: Retrieve commit statistics for a transaction
---

# Managed and Omni PROFILE and CommitStats across three index layouts

On December 4, 2026 JST, managed Spanner GoogleSQL (Enterprise,
`regional-asia-northeast1`) matched the retained Spanner Omni
`2026.r4-lts.3` linux/arm64 measurements for every measured `PROFILE` scan
count and `CommitStats` case in the [schema-pair fixture](https://github.com/apstndb/spanalyzer/pull/159).
Both engines used the same SQL, `INT64` bindings, and 1,000-row seed.
All managed profiles reported optimizer version 9, which the workload
also requested on Omni. The [observations](evidence/managed-profile-schema-20261204/observations.json)
retain the runtime identities, input and seed hashes, scan operators,
and per-run counts.

| Metric | Managed (no index / regular / STORING) | Omni (no index / regular / STORING) |
| --- | --- | --- |
| SELECT by `Seq`, `PROFILE` rows scanned | 1000 / 2 / 1 | 1000 / 2 / 1 |
| Each UPDATE and DELETE, `PROFILE` rows scanned | 1 / 1 / 1 | 1 / 1 / 1 |
| UPDATE `Seq`, `CommitStats` mutation count | 2 / 4 / 5 | 2 / 4 / 5 |
| UPDATE `Payload`, `CommitStats` mutation count | 2 / 2 / 4 | 2 / 2 / 4 |
| DELETE with `THEN RETURN`, `CommitStats` mutation count | 1 / 2 / 2 | 1 / 2 / 2 |

The `SELECT` reads `Id` and `Payload` at `Seq=990` without a forced-index
hint. With no index, `Samples` scanned all 1,000 rows. With the regular
index, Spanner read one index row and looked up one base-table row for
`Payload`. Adding `STORING (Payload)` let the covering index return both
columns after scanning one index row. Each write targeted `Id=7` and
affected one row. Across the nine managed commits, storing `Payload`
added one mutation unit to the key update and two to the payload-only
update compared with the regular index, while the `DELETE` cost two
mutation units under either index.

## Reproduce

Use the exact [DDL, seed and workload files](evidence/managed-profile-schema-20261204/fixture/)
with the [probe source](evidence/managed-profile-schema-20261204/probe.go.txt)
and spanalyzer at `da8d4b203673f8e0c4653a9079db66e93c26f8b0`. The probe
is a Go test in the `cmd/spanner-query-gen` package. In the overlay
JSON's `Replace` map, map the absolute path of a new
`cmd/spanner-query-gen/managed_index_profile_probe_test.go` to the
absolute path of `probe.go.txt`. Set `INDEX_PROFILE_DB` to the full name
of an empty disposable GoogleSQL database, `INDEX_PROFILE_FIXTURE` to
the fixture directory, and `INDEX_PROFILE_OUT` to an existing output
directory. Run `go test -overlay <overlay.json> ./cmd/spanner-query-gen -run '^TestManagedIndexProfile159$' -count=1`
with `SPANNER_EMULATOR_HOST` unset.

The probe recreates `Samples` for each layout, applies its index DDL
before inserting the seed, and verifies all 1,000 rows. For each case
and layout it runs one warmup and four measured `PROFILE` executions,
running each DML `PROFILE` in a separate rolled-back read-write
transaction. The initial runner stopped at regular-index
`update-payload` round 2 with `Aborted` and had no in-process retry
loop, having already completed `no-index`. The updated runner resumed on
the same database with `INDEX_PROFILE_RESUME_REGULAR=1`, verified the
existing DDL and full seed, and repeated the regular-index layout before
running `STORING`. The retained updated probe allows up to eight attempts
per aborted DML `PROFILE` transaction, and no in-process retries were
logged on the resumed run. The comparison uses the 60 complete managed
profiles from the three completed layouts (48 measured plus 12 warmups)
and excludes partial measurements from the aborted attempt.

To measure write costs, the probe commits each DML statement separately
with `return_commit_stats` enabled, checking that it affects one row and,
for the `DELETE`, returns `(7, 'original')`. It then restores row 7 in a
separate transaction and verifies the full seed before the next probe so
that only the measured statement contributes to `CommitStats`. After the
run, the disposable database was deleted and a subsequent describe
returned `NOT_FOUND`.

Managed layouts ran sequentially in one database. The Omni runs used
separate fixture databases, alternating the order of the profiled sides
and opening fresh databases for the committed probes.
This comparison covers scan counts and mutation counts for this fixture
only and makes no latency or workload-wide claim.
