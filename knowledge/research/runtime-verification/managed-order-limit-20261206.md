---
type: Research Note
title: Managed Spanner replay of ORDER BY LIMIT, commit waits, and request tags
description: A managed GoogleSQL replay checks the pinned Omni cases and targeted SQL changes in four documentation mirror commits.
tags: [managed-spanner, spanner-omni, order-by, locks, query-stats, runtime-verification]
status: draft
sources:
  - id: managed-capture
    resource: evidence/managed-order-limit-20261206/observations.json
    title: Paired SQL, operator counters, transaction outcomes, and mirror checks
  - id: omni-baseline
    resource: omni-order-limit-replay-20261206.md
    title: Pinned Omni baseline from PR 161
  - id: mirror
    resource: https://github.com/apstndb/spanner-docs-mirror/compare/dd0965a4c42deb097a71025b29234d0309c5d45f...ebc4d5310109ba51b4b9216468e7d17311e46762
    title: Documentation mirror diff through December 5 UTC
  - id: query-stats
    resource: https://docs.cloud.google.com/spanner/docs/introspection/query-statistics
    title: Query statistics and aggregation rules
  - id: null-filtered-indexes
    resource: https://docs.cloud.google.com/spanner/docs/secondary-indexes#null-indexing-disable
    title: Eligibility for null-filtered secondary indexes
---

# Managed Spanner replay of ORDER BY LIMIT, commit waits, and request tags

On December 6, 2026 JST, managed Spanner GoogleSQL (Enterprise,
`regional-asia-northeast1`) matched the [Omni baseline](omni-order-limit-replay-20261206.md)
across all 26 `PROFILE` scan counts and all 81 `550 ms` commit-wait
outcomes, using the same seed, DDL, SQL, and client version. The managed
replay used one disposable database and recreated `Songs` between
layouts. Separately from the direct Omni comparison, the same database
also ran targeted SQL and DML statistics checks drawn from recent
documentation mirror changes. The [evidence](evidence/managed-order-limit-20261206/observations.json)
records the exact SQL, paired results, and mirror checks.

## PROFILE and optimizer versions

On the three-row fixture, both engines reported scan counts of `1, 3, 3, 3, 3`,
including the forced reverse scan at optimizer v5 and v9 and the v9
descending primary-key control. On the 1,000-row fixture, the counts
below held at each of optimizer v4, v5, and v9, with the service
reporting the requested optimizer version on every profile.

| Projection | ORDER BY | Forced index direction | Index rows | Base rows | Total |
| --- | --- | --- | ---: | ---: | ---: |
| `SongName` | ASC | ASC | 1 | 0 | 1 |
| `SongName` | DESC | ASC | 1000 | 0 | 1000 |
| `SongName` | DESC | DESC | 1 | 0 | 1 |
| `Duration` | ASC | ASC | 1 | 1 | 2 |
| `Duration` | DESC | ASC | 1000 | 1 | 1001 |
| `Duration` | DESC | DESC | 1 | 1 | 2 |
| `*` | DESC | DESC | 1 | 1 | 2 |

For `SELECT *`, both engines placed the extra v5 `Sort Limit` on the Map
side of the back join. The descending index read one row.
Versions v4 and v9 omitted that sort.

## Reader release and writer commit

The managed probe ran the same 100-row fixtures and writer DML as Omni,
repeating each case three times and restoring the updated row afterward.
It timed DML and `Commit` separately, releasing the reader if DML
remained pending at 550 ms (no DML reached that threshold) and applying
the same 550 ms guard to `Commit` before reading the written row on
success. All 81 writers committed successfully.

| Ascending-only layout | Writer updates row 80 | Pending at 550 ms, managed / Omni |
| --- | --- | --- |
| Unbounded ascending `LIMIT 1` | `0080` to `other-row` | 3/3 · 3/3 |
| `SongName < '0010'` and ascending `LIMIT 1` | Same change, both keys outside | 0/3 · 0/3 |
| Same bounded read | `0080` to `0000`, entering the range | 3/3 · 3/3 |

The matched matrix also includes the point-read controls, unindexed
`Duration` updates, reverse variants, and the two-index layout. Running
the ascending query in `PROFILE` mode still reported one scanned row
while delaying a concurrent index-key update outside that returned row.
These waits identify contention outcomes for this fixture. Physical
lock keys and modes were outside the probe scope.

## Query statistics

The two exact tagged SELECTs succeeded in both managed invocations.
The first managed bucket showed one row with execution count 1.
A repeat poll still showed 1 for that bucket. The second bucket
showed one row with execution count 2, matching Omni. The
`TEXT_FINGERPRINT` was `-3303096825799758028` in all three observations.
The two untagged SELECTs remained separate at count 1 per statement
in each managed replay. The displayed representative was `tagged_a`
in the first managed bucket and `tagged_b` in the second.

Separate controls grouped two identical or two different SELECTs
under each shared tag with count 2. A third control ran two base-table
queries twice each under one tag. Its first observed bucket contained
one entry with count 3 for four successful calls. These observations
establish grouping when the executions are captured. The probe did
not isolate the reason for the missing counts, and bucket counts can vary between runs.
[Query-statistics intervals and capture scope](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics)

Query-statistics documentation defines the fingerprint input as
`REQUEST_TAG` when present and `TEXT` otherwise (with partitioned DML
always using `TEXT`), without naming the hash algorithm. In an offline
comparison across four distinct `REQUEST_TAG` values and two untagged
`SELECT` strings from the retained evidence, raw UTF-8 FarmHash
Fingerprint64 (signed `INT64`, matching the documented SQL
`FARM_FINGERPRINT` example for `"1footrue"`) differed from
`TEXT_FINGERPRINT` for all six inputs. For example, `claim-tag-20261206`
hashed offline to `6106788227346200798`. Query statistics recorded
`-3303096825799758028`. This rules out direct `FARM_FINGERPRINT(input)`
on raw `REQUEST_TAG` or `TEXT` in this fixture, while leaving hashing
after internal transformation and other algorithms open.
[GoogleSQL hash functions](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/hash_functions)

## Documentation mirror checks

The [mirror comparison](https://github.com/apstndb/spanner-docs-mirror/compare/dd0965a4c42deb097a71025b29234d0309c5d45f...ebc4d5310109ba51b4b9216468e7d17311e46762)
covers four December 2–5 UTC commits and 64 paths, including 46 managed
documentation paths and 14 Omni documentation paths. Managed release
notes add GA for visual graph modeling and a client-library fix. Other
changes cover SDK setup, FK and index eligibility, query statistics,
timestamp pushdown, queues, types, and search-index DDL. The Omni
release-note changes describe Azure deployment and the r4 LTS.3 and
r5.2 patches. The managed checks below exercise SQL behavior on the
test database, including cases described in the changed references.

- A forced two-column `NULL_FILTERED` index with a parameter array
  required an explicit `IS NOT NULL` on both nullable columns in
  this fixture. The scalar `IN (@x)` control worked with just the
  guard on the other nullable column. The base-table query returned
  both matching first names, including the row with a NULL last name.
  For each forced composite FK backing index, a guard on `Y` alone
  (`Y IS NOT NULL`) was rejected. Adding `X IS NOT NULL` made the
  lookup succeed. The FK probe covered these two forms.
  [Secondary indexes](https://docs.cloud.google.com/spanner/docs/secondary-indexes#null-indexing-disable)
- `CREATE SEARCH INDEX IF NOT EXISTS` returned `InvalidArgument`.
  Plain `CREATE SEARCH INDEX` and `DROP SEARCH INDEX IF EXISTS`
  succeeded. The latter also succeeded after the index was absent.
- The timestamp-pushdown hint was accepted as omitted, `TRUE`, and
  `FALSE` on a non-tiered control. That check covers hint admission
  and result equality. A spill-policy fixture is needed to measure
  SSD and HDD reads.
  [Timestamp predicate pushdown](https://docs.cloud.google.com/spanner/docs/sql-best-practices#optimize-timestamp-predicate-pushdown)
- The UUID comparison with a string literal and the
  array-of-STRUCT-of-array example succeeded. The typed STRUCT
  constructor with an input alias failed. The locality-group
  table-size catalog included `USED_SSD_BYTES` and `USED_HDD_BYTES`
  and omitted a combined `USED_BYTES` column.

Ordinary DML, batch DML, and partitioned DML produced four rows in
one managed minute bucket. Two tagged UPDATEs shared one
`QUERY` entry with execution count 2 and statement count 2. Two
untagged batches of two and three identical UPDATEs shared a
single entry with execution count 2, statement count 5,
`AVG_ROWS_WRITTEN=2.5`, `AVG_ROWS_SCANNED=2.5`, and
`TEXT_TRUNCATED=TRUE`. Each tagged partitioned UPDATE instead
had its own `PARTITIONED_QUERY` row and fingerprint. Both had count
1 and an empty reported request tag. These cases exercised an indexed
table. They do not isolate maintenance CPU from statement CPU.
[Query statistics for DML and batch DML](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics)

## Replay and cleanup

Use the Go workspace pinned at `b06d5ba` and the
[retained producers](evidence/managed-order-limit-20261206/) with managed
Application Default Credentials. Set `ORDER_REPLAY_DB` to the full
resource name of a newly created, empty, disposable GoogleSQL database
whose ID starts with `order161-`, and leave `SPANNER_EMULATOR_HOST` unset.
Copy the retained producers into a scratch directory, removing the
`.txt` suffix. From the repository root, use `go run` with the path
to each individual `.go` file. Run `profiles.go` first with
`PROFILE_ROWS=3`, then with that variable unset. Run `locks.go` next
with `LOCK_DESC_INDEX` unset, then with `LOCK_DESC_INDEX=1`. The probe
recreates the test table for each layout. In this capture, after the
`PROFILE` and lock phase finished at `03:02:26Z` (`managed.replay_end_utc`),
`tagcheck.go`, `tagscan.go`, and `mirror-probe.go` overlapped against the
same database. Those statistics checks may also be launched separately,
allowing completed minute buckets to become visible.

The disposable database was deleted and a subsequent describe returned
`NOT_FOUND`.
