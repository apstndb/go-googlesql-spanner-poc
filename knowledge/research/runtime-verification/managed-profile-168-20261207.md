---
type: Research Note
title: Managed replay of the optimizer-8 PROFILE schema matrix
description: Managed Spanner and Spanner Omni agree on scan work and commit mutation counts for three layouts using the same configuration, bindings, and 1,000-row seed.
tags: [managed-spanner, spanner-omni, profile, mutation-count, secondary-index]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-168-20261207/observations.json
    title: Managed captures and measurements extracted from the Omni schema matrix
  - id: implementation
    resource: https://github.com/apstndb/spanalyzer/pull/168
    title: Registered PROFILE workload and multi-candidate capture
  - id: query-options
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/QueryOptions
    title: Per-query optimizer options
  - id: commit-stats
    resource: https://docs.cloud.google.com/spanner/docs/commit-statistics
    title: Retrieve commit statistics for a transaction
---

# Managed replay of the optimizer-8 PROFILE schema matrix

On December 7, 2026 JST, managed Spanner GoogleSQL (Enterprise,
`regional-asia-northeast1`) matched Spanner Omni `2026.r4-lts.3`
(`linux/arm64`) across the three layouts from the [#168 smoke test](https://github.com/apstndb/spanalyzer/pull/168).
A rerun from the merged #168 source reproduced the original Omni scan and
mutation counts.
Both engines reported optimizer version 8 for every `PROFILE`. The commit
probes also sent version 8 through query options. `CommitStats` records
the mutation count. [Observations](evidence/managed-profile-168-20261207/observations.json)

| Layout | SELECT rows scanned, managed / Omni | UPDATE rows scanned, managed / Omni | UPDATE `mutation_count`, managed / Omni |
| --- | ---: | ---: | ---: |
| No index | 1,000 / 1,000 | 1 / 1 | 2 / 2 |
| Regular index on `Seq` | 1,000 / 1,000 | 1 / 1 | 2 / 2 |
| Covering index on `Seq` with `STORING (Payload)` | 10 / 10 | 1 / 1 | 4 / 4 |

With the regular index, both engines still scanned the `Samples` table.
The covering index supplied all projected columns from `SamplesBySeq`.
Storing `Payload` in that index doubled the mutation count for a
payload-only update.

This replay uses a range `SELECT` and a payload-only `UPDATE`. Because
the [December 4 comparison](managed-profile-schema-20261204.md) used a
different workload and optimizer version, differences in scan counts
between the two notes cannot isolate the effect of optimizer version.

## Reproduce

The [fixture files](evidence/managed-profile-168-20261207/fixture/) hold
the exact three DDL variants, seed, `querygen.yaml`, and typed
`cases.json` from the Omni run. The seed sets `Id=Seq` for 1 to 1,000
with `Payload='seed'`, and the workload runs these unhinted statements:

```sql
SELECT Id, Seq, Payload FROM Samples WHERE Seq > @seq ORDER BY Seq
```

Bind `seq` as `INT64` to `990` (returning `Id` and `Seq` 991 through
1,000 in order, each with `Payload='seed'`).

```sql
UPDATE `Samples` SET `Payload` = @Payload WHERE `Id` = @Id
```

Bind `Id=1` as `INT64` and `Payload='changed'` as `STRING`. The seed
check returned 1,000 rows with the same digest on both engines.

For Omni, run the following from the repository root at
`52a343ed1d0316c3f51714766cb0278cb7be1a33` with a `linux/arm64`
container runtime. Set `fixture` to the absolute path of the retained
fixture directory, which is stored with this note.

```sh
fixture=/absolute/path/to/retained/fixture
go run ./cmd/spanner-query-gen profile-compare \
  --config "$fixture/querygen.yaml" --catalog app --cases "$fixture/cases.json" \
  --fixture "$fixture/fixture.json" --baseline-ddl "$fixture/baseline.sql" \
  --candidate-ddl "$fixture/regular.sql" --candidate-ddl "$fixture/covering.sql" \
  --runtime-targets runtime_targets.json --optimizer-version 8 --measure-commit-stats
```

For managed Spanner, build the [probe](evidence/managed-profile-168-20261207/probe.go.txt)
at the same commit. In an overlay JSON `Replace` map, map the absolute
path of a new `cmd/spanner-query-gen/managed_profile_168_probe_test.go`
to the absolute path of `probe.go.txt`. Set `PROFILE_168_DB` to an
empty disposable GoogleSQL database resource name, `PROFILE_168_FIXTURE`
to the fixture directory, and `PROFILE_168_OUT` to an existing output
directory, with `SPANNER_EMULATOR_HOST` and `SPANNER_OPTIMIZER_VERSION`
unset. From `cmd/spanner-query-gen`, run:

```sh
CGO_ENABLED=0 GOWORK=off go test -overlay /absolute/path/to/overlay.json \
  -run '^TestManagedProfile168$' -count=1 -timeout=13m .
```

The managed probe recreates `Samples` for each layout, applies its index
DDL before seeding, runs one read `PROFILE` and one rolled-back DML
`PROFILE`, re-verifies the full seed, then commits the same `UPDATE`
with `return_commit_stats` enabled (confirming one affected row and
reading back the updated payload). Omni uses freshly seeded databases
per pair and per commit probe. Only the PROFILE captures expose the
effective optimizer version. After the run, the managed database was
deleted and a subsequent describe returned `NotFound`.
