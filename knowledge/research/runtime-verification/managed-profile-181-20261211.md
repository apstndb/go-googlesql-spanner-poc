---
type: Research Note
title: Managed replay of the optimizer-9 PROFILE schema matrix and foreign-key scan
description: Matched GoogleSQL captures compare backing-index attribution, scan work, and DML and Mutation API CommitStats on managed Spanner and Spanner Omni.
tags: [managed-spanner, spanner-omni, profile, foreign-key, mutation-count, secondary-index]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-181-20261211/observations.json
    title: Managed and Omni scan, index, and commit observations
  - id: implementation
    resource: https://github.com/apstndb/spanalyzer/pull/181
    title: Observed index attribution and shared PROFILE baselines
---

# Managed replay of the optimizer-9 PROFILE schema matrix and foreign-key scan

On December 11, 2026 JST, managed Spanner GoogleSQL (Enterprise, `regional-asia-northeast1`) and Spanner Omni `2026.r4-lts.3` (`linux/arm64`) matched on all 24 measured matrix scan counts and all 16 `CommitStats.mutation_count` values from the [#181 fixture](https://github.com/apstndb/spanalyzer/pull/181). An Omni rerun from the merged source also matched the PR's retained scan and mutation counts, and both engines reported optimizer version 9 for every `PROFILE`. [Case-level observations](evidence/managed-profile-181-20261211/observations.json)

## Foreign-key backing index

The FK fixture creates `Events` with primary key `(Shard, Id)` and a nullable `Code` column referencing `CodeDomain(Code)`. With 1,000 rows in each table, the unhinted read binds `code` as `STRING` to `code0042` and returns one row.

```sql
SELECT Shard, Id, Payload FROM Events WHERE Code = @code
```

On both engines, `INFORMATION_SCHEMA` returned the physical backing index `IDX_Events_Code_N_8C3BE9F1C0671DD9` on `Events` with key `Code`, `SPANNER_IS_MANAGED=TRUE`, `IS_NULL_FILTERED=TRUE`, and `IS_UNIQUE=FALSE`. The reconciled spanalyzer catalog for the managed run inferred the FK selector `EventsCodeRef:referencing` by reconciling the observed index keys with the DDL.

| Local DDL passed to `--scan-ddl` | Observation status, both engines | Backing-index equality prefix | Source index on the `Events` scan |
| --- | --- | ---: | --- |
| Omitted | Absent | Absent | Absent |
| Matches the database | `observed` | 1 | Node 6, `index_back_join_candidate` |
| Declares an extra `ExtraIndex` | `rejected` | Absent | Absent |

Each capture scanned two rows, one in the backing index and one in the base table. The physical index name appeared in every scan report. Matching `--scan-ddl` supplied the key prefix and back-join attribution. With mismatched DDL, the tool retained the declared targets. Omitting DDL left those annotations absent.

## Scan and commit counts

The 1,000-row `Samples` seed sets `Id=Seq` and `Payload='original'`. Both `SELECT` and `UPDATE` bind `key` as `INT64` to `42`, both DML and Mutation API `INSERT` use `(2001, 2001, 'new')`, and the Mutation API `DELETE` targets key `42`.

```sql
SELECT Id, Seq, Payload FROM Samples WHERE Seq = @key;
UPDATE Samples SET Payload = 'updated' WHERE Id = @key;
INSERT INTO Samples (Id, Seq, Payload) VALUES (2001, 2001, 'new');
```

The table below lists the common counts observed on both managed Spanner and Omni.

| Layout | SELECT rows scanned | DML UPDATE mutations | DML INSERT mutations | Mutation INSERT mutations | Mutation DELETE mutations |
| --- | ---: | ---: | ---: | ---: | ---: |
| No index | 1,000 | 2 | 3 | 3 | 1 |
| Regular index on `Seq` | 2 | 2 | 4 | 4 | 2 |
| `Seq` index with `STORING (Payload)` | 1 | 4 | 5 | 5 | 2 |
| Covering `Seq` index plus an index on `Payload` | 1 | 6 | 6 | 6 | 3 |

The regular index read one index row and fetched `Payload` from the base table, while the two covering layouts read only one index row. Across all four layouts, DML `PROFILE` scanned one row for `UPDATE` and zero rows for `INSERT`, and each DML statement affected one row. DML commit probes requested optimizer version 9, whereas the effective optimizer version is recorded only in `PROFILE` stats. Mutation API probes buffered one write per commit.

## Reproduce

Run from `spanalyzer` commit `13d565060944cbc2cd626762179a42b60c4019e7` using the [exact fixture files](evidence/managed-profile-181-20261211/fixture/). For the Omni matrix, run from the repository root with the pinned image and `SPANNER_EMULATOR_HOST` unset.

```sh
fixture=/absolute/path/to/retained/fixture
go run ./cmd/spanner-query-gen profile-compare \
  --capture "$fixture/workload.json" --fixture "$fixture/seed.json" \
  --baseline-ddl "$fixture/baseline.sql" --candidate-ddl "$fixture/candidate-plain.sql" \
  --candidate-ddl "$fixture/candidate-covering.sql" --candidate-ddl "$fixture/candidate-two.sql" \
  --warmup 1 --repeat 2 --optimizer-version 9 --measure-commit-stats \
  --mutation-scenarios "$fixture/scenarios.json"
```

For managed Spanner, use the [Go test probe](evidence/managed-profile-181-20261211/probe.go.txt) via a Go `-overlay` JSON `Replace` map that maps the absolute path of a new `cmd/spanner-query-gen/managed_profile_181_probe_test.go` to the probe file.

- Set `PROFILE_181_DB` to the full resource name of an empty disposable GoogleSQL database, `projects/PROJECT/instances/INSTANCE/databases/pr181-pf-HHMMSS-xxxxxx`. Use six lowercase hex digits for the ID suffix.
- Set `PROFILE_181_FIXTURE` and `PROFILE_181_OUT` to the absolute fixture and output directories, and unset `SPANNER_EMULATOR_HOST`.
- For the [Omni FK probe](evidence/managed-profile-181-20261211/omni-fk-probe.go.txt), use the same overlay pattern with a distinct test filename, set `PROFILE_181_TASK` to a directory containing `fixture/` and `runtime/`, and run `-run '^TestOmniProfile181FK$'`.

```sh
CGO_ENABLED=0 go test -overlay /absolute/path/to/overlay.json \
  ./cmd/spanner-query-gen -run '^TestManagedProfile181$' -count=1 -timeout=13m
```

On managed Spanner, the probe recreated the table for each layout in a single disposable DB. It ran one warmup and two measured captures per statement, and rolled back every DML `PROFILE`. The no-index `UPDATE` warmup succeeded after one retry on `Aborted`. After each measured commit, the probe verified its effect, restored the row in a separate transaction, and checked the full seed digest. The managed DB was deleted and confirmed absent at 20:12:11 JST. Omni used dedicated seeded databases for workloads and commits and reused the matching baseline captures across candidates. This comparison covers scan and mutation counts for the fixture.
