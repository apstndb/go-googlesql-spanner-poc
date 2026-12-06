---
type: Research Note
title: ORDER BY LIMIT scans, commit contention, and request tags in Spanner Omni
description: A pinned Omni replay measured the effect of index direction and coverage on scans and tested concurrent commits and query-statistics grouping independently.
tags: [spanner-omni, query-plan, order-by, limit, locks, query-stats, runtime-verification]
status: draft
sources:
  - id: replay
    resource: evidence/omni-order-limit-replay-20261206/observations.json
    title: Per-case PROFILE, Commit RPC and query-statistics measurements
  - id: secondary-indexes
    resource: https://docs.cloud.google.com/spanner/docs/secondary-indexes
    title: Spanner secondary indexes
  - id: request-tags
    resource: https://docs.cloud.google.com/spanner/docs/introspection/troubleshooting-with-tags
    title: Spanner request-tag grouping
---

# ORDER BY LIMIT scans, commit contention, and request tags in Spanner Omni

On December 6, 2026 JST, Spanner Omni `2026.r4-lts.3` (`linux/arm64`)
executed 26 `PROFILE` queries, 81 controlled writer commits, and a
query-statistics grouping check. The [observations](evidence/omni-order-limit-replay-20261206/observations.json)
record the image digest, exact SQL, settings, and case-level results.
Managed Spanner and Emulator behavior remain unmeasured here.

The [managed replay](managed-order-limit-20261206.md) records the later cross-engine comparison.

## Scan work and sort placement

A three-row `Songs` fixture with primary key `(SingerId, AlbumId, TrackId)`
and ascending index `SongsBySongName(SongName)` established the baseline.
Sorting ascending with `LIMIT 1` at optimizer v9 had `Full scan=true`
and stopped after scanning one row. Reverse `LIMIT 1` at v5 and v9
scanned all three rows and introduced `Sort Limit`. The indexed `SELECT *`
and the descending primary-key query also scanned all three rows, with
the latter using a base-table scan.

A 1,000-row fixture (`SongName` `0001` to `1000`) added `Duration` and a
second index on `SongName DESC`. All seven forced-index query shapes ran
at optimizer v4, v5, and v9, with every response reporting the hinted
optimizer version.

| Projection and order | Forced index | Index rows | Table rows | Total scanned |
| --- | --- | ---: | ---: | ---: |
| `SongName`, ascending | Ascending | 1 | 0 | 1 |
| `SongName`, descending | Ascending | 1000 | 0 | 1000 |
| `SongName`, descending | Descending | 1 | 0 | 1 |
| `Duration`, ascending | Ascending | 1 | 1 | 2 |
| `Duration`, descending | Ascending | 1000 | 1 | 1001 |
| `Duration`, descending | Descending | 1 | 1 | 2 |
| `*`, descending | Descending | 1 | 1 | 2 |

For `SELECT *` on the descending index, v5 places `Sort Limit` in the
Map side of the back join (`Distributed Cross Apply`). The index
scan reads one row at every tested optimizer version. These plans
show the effect of matching explicit index direction for these shapes.
[Secondary indexes](https://docs.cloud.google.com/spanner/docs/secondary-indexes)

## Read-write contention

The probe restored the updated row after each case in the 100-row
fixture. The reader executed its query inside a held read-write
transaction. The writer finished DML and called the `Commit` RPC, and
the reader rolled back after the RPC finished or after 550 ms, whichever
came first. Each case ran three times, and the probe verified every
commit by reading the updated row. The table below covers the
ascending-index-only layout.

| Reader | Writer | Commit still pending before reader release |
| --- | --- | ---: |
| No reader | Move another `SongName` outside the original values | 0/3 |
| Point read of `Duration` | Update the same cell | 3/3 |
| Point read of `Duration` | Update another row | 0/3 |
| Ascending or descending `LIMIT 1` on the ascending index | Update another row's unindexed `Duration` | 0/3 per order |
| Ascending `LIMIT 1` | Move a non-returned index key to `0079x`, leaving `0001` first | 3/3 |
| Ascending `LIMIT 1`, no predicate | Move row 80 from `0080` to `other-row` | 3/3 |
| Ascending `LIMIT 1`, with `SongName < '0010'` | Move row 80 from `0080` to `other-row` (outside-to-outside) | 0/3 |
| Same bounded read | Move row 80 from `0080` to `0000` (outside-to-inside) | 3/3 |

A separate layout with both index directions reproduced those controls.
With the descending index forced, the writer waited in 3/3 contests
when changing a non-returned key while leaving `0100` first. The writer
also waited in 3/3 contests against the ascending read in `PROFILE` mode
(`rows_scanned=1`) when changing the other row's key to `other-row`.

All 81 DML statements affected one row, and all 81 commits succeeded.
Every commit still pending at 550 ms completed after the reader rolled
back. The writer waited on a key outside the one row returned by the
ascending scan, and adding the bounded predicate changed which updates
waited. The probe measured contention only and did not inspect physical
lock keys or lock modes.

## Request-tag grouping

In one `QUERY_STATS_TOP_MINUTE` bucket, `SELECT 900001 AS tagged_a` and
`SELECT 900002 AS tagged_b` shared one request tag and grouped into a
single row with execution count 2 and fingerprint `-3303096825799758028`.
The two untagged statements produced separate rows with execution count 1
each. Polling matched the target tag and exact untagged texts while
retaining `INTERVAL_END`. An earlier invocation of a separate probe on
the same image reported `tagged_b` as the representative `TEXT`. The
observations record that run's producer and capture hashes. The final
run reported `tagged_a` with the same fingerprint and execution count.
[Request tags](https://docs.cloud.google.com/spanner/docs/introspection/troubleshooting-with-tags)

## Replay

Use the Go client pinned by spanalyzer at `2a6c5c7` (`v1.96.2`). Copy the
[PROFILE producer](evidence/omni-order-limit-replay-20261206/profiles.go.txt)
and [lock producer](evidence/omni-order-limit-replay-20261206/locks.go.txt)
to separate `.go` files in scratch and run `go run` from the repository
root with `go.work` active and one file argument at a time. Start a
disposable container from the image digest recorded in the observations
with `start-single-server --listen-addresses=0.0.0.0`, publish gRPC port
`15000` on a loopback host port, and set `OMNI_ENDPOINT` to
`127.0.0.1:port` for each probe.

Run the PROFILE producer with `PROFILE_ROWS=3` for the three-row fixture
and unset it for the 1,000-row and query-statistics checks. For the
tag-grouping comparison, confirm that both tagged executions and both
untagged controls land in the same `INTERVAL_END`. If they span minute
buckets, repeat the probe in a fresh container before comparing counts.
Run the lock producer with `LOCK_DESC_INDEX` unset for the
ascending-index-only layout and `LOCK_DESC_INDEX=1` for the two-index
layout. Each invocation creates and seeds its own local fixture database.
Use a fresh container for another complete replay. The container used for
this run was removed after the checks.
