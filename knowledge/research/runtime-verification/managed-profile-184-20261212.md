---
type: Research Note
title: Managed replay of the PROFILE selectivity fixtures
description: Forced base-table and secondary-index scan counts for the 1% and 90% PROFILE fixtures on managed Spanner and Omni.
tags: [managed-spanner, spanner-omni, profile, secondary-index, selectivity]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-184-20261212/observations.json
    title: Paired PROFILE scan counters and seed checks
  - id: implementation
    resource: https://github.com/apstndb/spanalyzer/pull/184
    title: Multi-fixture PROFILE comparison
---

# Managed replay of the PROFILE selectivity fixtures

Managed Spanner GoogleSQL (Enterprise, `regional-asia-northeast1`)
matched all four `rows_scanned` values in the retained #184 Spanner Omni
`2026.r4-lts.3` (`linux/arm64`) capture. The managed replay ran on
December 12, 2026 JST, and the Omni capture ran on December 11 JST.
Both engines reported effective optimizer version 9 in their `PROFILE`
query statistics. [#184](https://github.com/apstndb/spanalyzer/pull/184) · [Paired observations and runtime identities](evidence/managed-profile-184-20261212/observations.json)

| Fixture (1,000 seeded rows each) | Rows returned | Managed base table | Managed index and back join | Omni base table | Omni index and back join |
| --- | ---: | ---: | ---: | ---: | ---: |
| Sparse, 1% match | 10 | 1,000 | 20 (10 + 10) | 1,000 | 20 (10 + 10) |
| Dense, 90% match | 900 | 1,000 | 1,800 (900 + 900) | 1,000 | 1,800 (900 + 900) |

`SamplesBySeq` has no `STORING (Payload)`. The forced index path read
one index entry and fetched one base-table row for each qualifying row.
The two forced paths returned identical typed row multisets within each
engine and fixture. The full seed hashes matched across engines.
The measurements cover scan work for the two forced plans and fixtures.

## Reproduction

Both fixtures create `Samples` with `Id INT64 NOT NULL` as the primary
key, `Seq INT64 NOT NULL`, `Payload STRING(100) NOT NULL`, and the index
`SamplesBySeq ON Samples(Seq)`. Both seed IDs 1 through 1,000 with
`Payload = 'original'`. The sparse fixture sets `Seq = Id`. The dense
fixture sets `Seq = 991` for IDs 1 through 900 and `Seq = 1` for the
remaining 100 rows. [Exact #184 inputs](evidence/managed-profile-184-20261212/fixture/)

```sql
SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound;
SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=SamplesBySeq} WHERE Seq > @bound;
```

The workload binds `@bound` as `INT64` to `990` and executes one
`PROFILE` per access path in the same read-only transaction for each
fixture. Run from the repository root at commit
`5d0fabdb0764933da16684d656104718a7eb2444` with the retained inputs
locally available and `SPANNER_EMULATOR_HOST` unset.

```sh
evidence=/absolute/path/to/retained/managed-profile-184-20261212
go run ./cmd/spanner-query-gen profile-compare \
  --capture "$evidence/fixture/workload.json" \
  --fixture "$evidence/fixture/sparse.json" \
  --fixture "$evidence/fixture/dense.json" --optimizer-version 9
```

For managed Spanner, use one empty, disposable GoogleSQL database. The
probe drops and recreates `Samples` and `SamplesBySeq` for the second
fixture and verifies that the read workload leaves each seed intact.
Export `PROFILE_184_DB` with the full resource name
`projects/PROJECT/instances/INSTANCE/databases/pr184-pf-HHMMSS-xxxxxx`,
using six lowercase hex digits for the suffix. Run the probe from the
same checkout and delete the disposable database afterward. The original
run confirmed `NotFound` at 03:36:07 JST. [Go test probe](evidence/managed-profile-184-20261212/probe.go.txt)

```sh
evidence=/absolute/path/to/retained/managed-profile-184-20261212
probe_out=$(mktemp -d)
jq -n --arg target "$PWD/cmd/spanner-query-gen/managed_profile_184_probe_test.go" \
  --arg src "$evidence/probe.go.txt" '{Replace:{($target):$src}}' > "$probe_out/overlay.json"
PROFILE_184_FIXTURE="$evidence/fixture" PROFILE_184_OUT="$probe_out" CGO_ENABLED=0 \
  go test -overlay "$probe_out/overlay.json" ./cmd/spanner-query-gen \
  -run '^TestManagedProfile184$' -count=1 -timeout=9m
```
