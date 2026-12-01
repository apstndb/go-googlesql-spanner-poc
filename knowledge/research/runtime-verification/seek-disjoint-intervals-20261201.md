---
type: Research Note
title: Seek width across separated integer ranges and parameter guards
description: Omni PROFILE controls distinguish scan-local seeks, residual predicates and early termination on gapped integer data.
tags: [spanner-omni, google-sql, query-plan, seekable-key-size, runtime-verification]
status: draft
sources:
  - id: previous
    resource: seek-count-prefix-units-20261129.md
    title: Earlier managed and Omni nested-prefix measurements
  - id: scan
    resource: https://docs.cloud.google.com/spanner/docs/query-operators-leaf#scan
    title: Scan properties and execution statistics
---

# Seek width across separated integer ranges and parameter guards

Two disjoint integer ranges and eight individual integer points returned
the same eight rows and read eight rows, but the Scan reported two and
eight seeks respectively. Forcing size zero preserved the leading equality
as a Seek Condition. Both queries then read rows in the gap between the
ranges and applied the remaining predicate as a residual.

## Reproduction

On December 1, 2026 JST, the probes used local GoogleSQL databases on Omni
2026.r4-lts.3 and 2026.r5.2 on `linux/arm64`. SQL optimizer hints selected v6 and v9 with
auto-parameterization off. PROFILE statistics confirmed the effective version.

```sql
CREATE TABLE Steps (A INT64 NOT NULL, Pos INT64 NOT NULL, Marker INT64 NOT NULL)
PRIMARY KEY (A, Pos, Marker);
```

For each A in 1, 2 and 3, insert one row at each multiple of ten from
10 through 330. Marker only distinguishes physical rows for this experiment.
To increase gap occupancy, insert 200 more rows with A=2 and Pos=150, using
distinct Marker values 1000 through 1199. Use a base-table scan with A=2,
order by Pos, and vary the hint and the predicate on Pos.

```sql
@{OPTIMIZER_VERSION=9, AUTO_PARAMETER='OFF'}
SELECT Pos
FROM Steps@{FORCE_INDEX=_BASE_TABLE, SEEKABLE_KEY_SIZE=2}
WHERE A=2 AND (Pos BETWEEN 20 AND 50 OR Pos BETWEEN 280 AND 310)
ORDER BY Pos;
```

| Predicate and hint | Rows read before / after insertion | Seek Count before / after |
| --- | ---: | ---: |
| Two ranges as above, size 2 | 8 / 8 | 2 / 2 |
| Eight stored points via `Pos IN UNNEST(@points)`, size 2 | 8 / 8 | 8 / 8 |
| Envelope 20–310 with `IF(Pos>50 AND Pos<280,0,1)=1`, size 2 | 30 / 230 | 1 / 1 |
| Two ranges, size 0 | 30 / 230 | omitted / omitted |

All four returned positions 20, 30, 40, 50, 280, 290, 300 and 310.
The two ranges and the IF form select the same integer domain. The eight
points select the same stored rows on this fixture. With no explicit size
the three predicate forms above reported size 2. With forced zero, the Scan
retained `A=2`, and the filter on Pos appeared in its parent's residual and
the distribution operator's Split Range. For the two ranges with
`LIMIT 1 OFFSET 4`, the result was 280. Size 2 read five rows at both
densities. At forced sizes 0 and 1 the exhausted Scan read 30 of the 33
rows under A=2 before insertion and 230 of 233 afterwards. The three
positions outside [20,310] were 10, 320 and 330. LIMIT 1 read one row
in both layouts. LIMIT 1 OFFSET 4 read 27 and 227. These counts support
clipping the outer bounds while reading through the occupied gap.

The complement form `Pos BETWEEN 20 AND 310 AND NOT (Pos>50 AND Pos<280)`
also returned those eight positions. At size 2 it read eight rows with
two seeks in both layouts. The equivalent IF form in the table read 30
or 230 rows with one seek. At size 0 the NOT form read 30 or 230 rows;
crossing the gap with OFFSET 4 required 27 or 227. A residual on Pos can
coexist with a Split Range that contains bounds on Pos. The size-zero
counts are consistent with bounding the outer interval and scanning its
occupied interior. Inferring a storage call from a missing counter would
go beyond this evidence.

## Integer adjacency

On the initial fixture, the following input arrays were bound to the same
INT64 array parameter. At size 2 and with no LIMIT, all integer values in
20–50 and 280–310 gave two seeks. Reversing the array and adding duplicates
preserved both seeks and the eight returned rows. Binding only the eight
stored positions gave eight seeks. Binding every integer from 20 through
310 gave one seek. Removing the single absent integer 155 left all thirty
result rows intact but increased Seek Count to two. The effect disappeared
with `LIMIT 1 OFFSET 4`, which was fulfilled before reaching the hole.

## Reading the two repositories

Spanalyzer's [plan contract guidance](../../../cmd/spanner-query-gen/PLAN_CONTRACTS.md)
treats raw width, constrained columns and predicate ownership as distinct
evidence. The earlier [nested-prefix measurements](seek-count-prefix-units-20261129.md)
also scope their formulas to the shape and exhaustion of the scan.

## Guards on a nullable secondary-index key

A second fixture used `Logs(Shard, Id, Note)` with primary key
`(Shard, Id)` and a regular index on nullable `Note`. The four rows
in that column were NULL, NULL, 'x' and 'x', with IDs 0–3 and
alternating shard values 1 and 2. The query selected Id, forced
`LogsByNote`, used `WHERE Note=@note` and ordered by Id. Each row below
describes the hit binding (`@note='x'`, `@x=1`, `@s=1`, `@flag=TRUE`
when used). We also tested a NULL note, a NULL x and a false flag.

| Additional predicate | Reported width | Returned IDs |
| --- | ---: | --- |
| None, or `@flag` | 0 | 2, 3 |
| `Note IS NOT NULL` or `@note IS NOT NULL` | 2 | 2, 3 |
| `@note IS NOT NULL AND @x IS NOT NULL` | 2 | 2, 3 |
| `Note IS NOT NULL AND @x IS NOT NULL` | 2 | 2, 3 |
| `Shard>@s AND @note IS NOT NULL` | 2 | 3 |

With two parameter null checks, the leaf Seek Condition contained the
null-safe equality on Note and both null checks. Its three conjuncts
mentioned one index column, yet the Filter Scan reported width two.
Counting distinct constrained columns or flattened conjuncts therefore
fails to predict the reported width. The `@flag` control shows why it
also matters where the optimizer places a condition.

With a NULL binding for `@note`, both `Note=@note` and
`Note=@note AND @flag` with `@flag=TRUE` returned zero rows. Both had
width zero and the same null-safe equality in the leaf Seek Condition.
The first Scan read the two NULL entries. The second query reported
`rows_scanned=0` at statement level. Its root Distributed Union ran once,
and the child Distributed Union, Filter Scan and Scan had no execution
statistics. Its Split Range included the boolean guard. This is consistent
with excluding the fragment before scanning. PROFILE does not expose the
exact evaluation step. An absent Scan statistic and an explicit statement
row count of zero are distinct observations.

The [paired observations](evidence/seek-disjoint-intervals-20261201/observations.csv) give scan and statement counters for each case. Blank scan counters indicate omitted PROFILE fields.

Across the two images, 256 matched range and gap cases, 60 array cases,
56 guard cases and 32 complement cases agreed on the returned IDs or positions, effective
optimizer version, displayed width, local work counters and the selected
condition text checked by the probes. The image digests were
`sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b`
for r4-lts.3 and
`sha256:7b8bcc80c16693536016fb75ea5d9a344119f3709364e06161ecbdd6f255bf21`
for r5.2. The new cases cover Omni only.
