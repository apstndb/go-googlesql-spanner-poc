---
type: Research Note
title: Seek counts across nested index prefixes on managed Spanner and Omni
description: Managed and Omni comparisons of composite-key seek counts, with model controls for early LIMIT, bounded key ranges and disjoint intervals.
tags: [managed-spanner, spanner-omni, google-sql, query-plan, seekable-key-size, runtime-verification]
status: draft
sources:
  - id: replay
    resource: evidence/seek-prefix-units-20261129/receipt.json
    title: Runtime identities, dates, scope, and comparison receipt
  - id: profiles
    resource: evidence/seek-prefix-units-20261129/profiles.csv
    title: Paired seek counts, scanned rows, returned row multisets, and plan fingerprints
  - id: fixture
    resource: evidence/seek-prefix-units-20261129/fixture.json
    title: Schema, seed data, and exact query matrix
  - id: plans
    resource: evidence/seek-prefix-units-20261129/plan-examples.json
    title: Projected operator metadata and predicates for representative cases
  - id: probe
    resource: evidence/seek-prefix-units-20261129/probe.go.txt
    title: Go PROFILE capture source
  - id: model-fixture
    resource: evidence/seek-prefix-units-20261129/model-controls/fixture.json
    title: Exact ten-row fixture and the 32-profile model control matrix
  - id: model-comparison
    resource: evidence/seek-prefix-units-20261129/model-controls/comparison.json
    title: Paired model control profiles, predictions and cleanup receipt
  - id: review-fixture
    resource: evidence/seek-prefix-units-20261129/model-controls/review-controls/fixture.json
    title: Ten-row fixture and model-discrimination SQL
  - id: review-profiles
    resource: evidence/seek-prefix-units-20261129/model-controls/review-controls/profiles.json
    title: Paired managed and Omni review controls, predictions and projected PROFILE fields
  - id: scan-operator
    resource: https://docs.cloud.google.com/spanner/docs/query-operators-leaf#scan
    title: Official Scan properties and statistics
---

# Seek counts across nested index prefixes on managed Spanner and Omni

Managed Spanner and Omni agreed on **771 GoogleSQL PROFILE pairs** across
the initial 707-profile suite and two 32-profile suites on a ten-row fixture.
Both returned the same row multisets and reported the same Scan Seek Count
(including absence), query-level scanned rows, effective key sizes and
captured plan projection. For the original 40-row fixture, filtering only
on `SingerId` yielded **7 seeks and 40 scanned rows at size 2** and **17
seeks and 4 scanned rows at size 3**. Adding the `FirstName` range
`['A', 'C')` while leaving `LastName` unbound yielded **5 seeks and 5
scanned rows at size 2** and **13 seeks and 4 scanned rows at size 3**.[^profiles]

## What adds seeks

The index orders by `FirstName`, `LastName`, then the implicit primary key
`SingerId`. With `FirstName` unbound or constrained by an ordinary range,
`LastName` unbound, and one contiguous `SingerId` interval, let *F* count the
distinct stored first-key prefixes within the leading range and let *P*
count the distinct stored two-key prefixes within that same range.
Count prefixes even if they contain no matching ID. These fixtures contain
no NULL names. When the scan exhausts the range, the measured counts are
`2F + 1` at size 2 and `2F + 2P + 1` at size 3.

| Exhausted control | F | P | Size 2 seeks | Size 3 seeks |
| --- | ---: | ---: | ---: | ---: |
| Original, ID range only | 3 | 5 | 7 | 17 |
| Original, first-name range and ID range | 2 | 4 | 5 | 13 |
| Fixed first-name count, widen pairs | 3 | 3 / 6 / 12 | 7 / 7 / 7 | 13 / 19 / 31 |
| Fixed pair count, widen first names | 1 / 2 / 4 | 4 | 3 / 5 / 9 | 11 / 13 / 17 |

Holding *F* and *P* fixed while reusing last names across first names leaves
these counts unchanged. Moving unmatched IDs below, across or above the
interval also leaves them unchanged. The 119 exhausted observations per
size in the main matrix include queries with zero, four and 48 matches.
The result multisets and prefix counts were checked against the literal
seed data. The additional skew sweep supplied 72 more exhausted profiles
per size.[^fixture][^profiles]

At size 2, the ID-only case shows an empty Seek Condition on Scan and
a SingerId Residual Condition on Filter Scan even though the Scan records
seven seeks. At size 3, the ID range enters the Seek Condition. The
official definition describes a count of lookups or seeks performed by
the Scan operator. The measured factors identify which prefix levels add
counts under these plans. PROFILE does not expose the individual storage
calls or the source of the `+1` term.[^plans][^scan-operator]

## LIMIT and predicate controls prompted by review

Claude Code and Antigravity independently checked the November 28 Omni
evidence. Both pointed out that the initial fulfilled-LIMIT profiles
covered only three distinct prefix-count points. The skew sweep placed one
match at each of six positions in four layouts. This gave 12 distinct
prefix-count points in 48 fulfilled profiles, all reproduced on managed.
In the LIMIT sweep both name keys are unbound and `SingerId` has one
contiguous interval. With a positive, fulfilled LIMIT in index order,
*F_seen* and *P_seen* count stored prefixes through the last returned row,
including traversed prefixes with no match. The measured counts are
`2F_seen` at size 2 and `2F_seen + 2P_seen - 1` at size 3. When fewer
rows match than the limit, the scan reports the exhausted counts.
A separate 96-profile control in the same sweep checked aligned and
non-aligned bounds on the middle name. Its counts agreed for bounds
selecting the same rows.[^profiles]

Antigravity also asked whether equality, discrete keys, scan order or
composite bounds change that accounting. Both engines produced these counts.

| Control | Size 2 seeks | Size 3 seeks |
| --- | ---: | ---: |
| Same Alice rows via ordinary first-name range, then via equality | 3 / 1 | 9 / 7 |
| First name ranged across three groups, last name fixed | 7 | 7 |
| Index order with LIMIT 1 / 2 / 3 | 2 / 2 / 4 | 3 / 5 / 11 |
| `ORDER BY SingerId DESC` with LIMIT 1 / 2 / 3 | 7 / 7 / 7 | 19 / 19 / 19 |
| Single contiguous ID interval, then two disjoint ID points | 7 / 7 | 19 / 25 |
| First-name lower bound alone, then add aligned or non-aligned last-name lower bound | 7 / 7 / 7 | 19 / 19 / 19 |

First-name equality, identical inclusive BETWEEN endpoints and singleton
`IN UNNEST` all gave `1 / 7` for the Alice case. When both name columns
were fixed, size 2 omitted Seek Count and size 3 reported one. Fixing
`FirstName` with index-ordered `LIMIT 1` gave `1 / 2` seeks in a
separate fixture. `LIMIT 0` used Empty Relation with no Seek Count.
The descending ID sort used Sort Limit and exhausted the range for each
positive limit. The composite lower-bound controls retained 19 seeks at
size 3. They did not show the predicted drop to 17 that would have
supported the first-prefix skipping hypothesis.[^profiles][^plans]

For the multi-point first-name control, two requested names covered eight
stored pairs. Adding zero, one, then two absent names gave `2 / 3 / 4` seeks
at size 2 and `18 / 19 / 20` at size 3, with the same four returned IDs and
the same scanned rows for each size. In that matrix the counts are `k`
and `k + 2P_matched`, where `k` is the number of distinct names requested
and `P_matched` counts the stored pairs under those names. The one-absent
case gave the same counts for literal IN, IN UNNEST, and equivalent OR.
At the leaf level, both IN forms added one seek per pair in the six-pair
two-point control. These are results for those specific discrete plans.[^profiles]

## Model checks on a separate ten-row fixture

On November 29 JST, managed Spanner and Omni `2026.r4-lts.3` agreed on all
32 profiles of the same ten-row fixture at optimizer version 9 with
`AUTO_PARAMETER='AUTO'`. All profiles returned only `SingerId = 100`.
The comparisons include `Seek Count` and its absence, rows scanned,
effective key sizes, and the captured relational plan fields. All 16
size-3 predictions made before the Omni run also held on managed.[^model-comparison]

For each name key, the half-open range and equality select the same value,
`F02` or `L02`. The fixture has one eligible pair (`F = P = 1`), with the
only match in the last stored pair. In index order, `LIMIT 1` stops at that
row. `LIMIT 2` drives the scan to exhaustion. Within each predicate shape
and size, the two limits had the same returned row, rows scanned, and
captured plan fields apart from Seek Count.[^model-fixture][^model-comparison]

| FirstName | LastName | Size 2 seeks, LIMIT 1 / 2 | Size 3 seeks, LIMIT 1 / 2 |
| --- | --- | ---: | ---: |
| Range | Range | 2 / 3 | 3 / 5 |
| Equality | Range | 1 / 1 | 2 / 3 |
| Range | Equality | 2 / 3 | 2 / 3 |
| Equality | Equality | Omitted / omitted | 1 / 1 |

The deltas fit one additional seek for each non-point range level that
enumerates prefixes above a deeper seekable column. At size 2, a LastName
range contributes no additional seek when FirstName is fixed. The
equal/equal plan uses auto-generated parameters in the original run.
Repeating all 16 LIMIT profiles on both engines with
`AUTO_PARAMETER='OFF'` produced the same counters and results
with literal predicates.[^model-comparison][^review-profiles]

With the names unconstrained, the same fixture has nine
`(FirstName, LastName)` pairs. The ID predicates were
`BETWEEN 100 AND 103`, `IN UNNEST([100,200])`, and
`IN UNNEST([100,200,300])`. IDs 200 and 300 have no rows. At size 3,
Seek Count rose from 25 to 34 to 43 while each query read one row.
At size 2, all three had seven seeks and read ten rows. The 25-to-34
comparison also changes predicate form. The 34-to-43 comparison adds
one absent point to the same `IN UNNEST` form. A separate paired control
used `IN UNNEST([100])` for the baseline and still measured 25 seeks,
so the all-list sequence also added nine per extra point.[^model-fixture][^model-comparison][^review-profiles]

When a FirstName range covers two names, adding an absent LastName
to a two-element list increased seeks from 7 to 9 at both sizes.
When both lists were explicit, the 2-by-2 case had 4 seeks and the
2-by-3 case had 6. A 3-by-2 list with one absent FirstName also had 6.
These controls fit one position per explicit pair when both lists are
known. The managed fixture was deleted after the replay, with
NotFound on describe.[^model-comparison]

## Competing explanations and review controls

Claude Code and Antigravity both identified limits of the aggregate model.
For the original predicates, one can assign a seek before and another
after the children of each FirstName, or move both after the children and
count one initial seek. These models agree on totals at each row boundary
where LIMIT can stop. A per-seek trace would be needed to distinguish
their ordering or map a counter increment to a storage call.

Two controls make different predictions without changing the ten-row seed.
The first checks whether a LastName upper bound stops enumeration before
excluded pairs. The second fixes FirstName and splits a single LastName
interval across a gap with no stored keys, or appends two empty intervals.
An independent entry attempt for each interval predicts one extra seek for
the gap and two for the empty intervals. A cursor that reuses a position
across intervals or propagates exhaustion across the empty intervals
predicts seven seeks throughout.[^review-fixture]

| Review control at size 3 | Competing predictions, seeks / rows scanned | Both engines measured |
| --- | --- | --- |
| `LastName < 'L02'` | Bounds stop enumeration 19 / 0. Visiting excluded pairs 22 / 0 or 25 / 1, depending on leaf probes. | **19 / 0** |
| `LastName >= 'L01' AND LastName < 'L02'` | Bounds stop enumeration 13 / 0. Visiting excluded pairs 16 / 0 or 19 / 1. | **13 / 0** |
| One range, split across an empty gap, append two empty ranges | Independent attempts 7, 8, 9. Position reuse or shared exhaustion 7, 7, 7. All at one scanned row. | **7, 8, 9 / 1 each** |

The upper-bound cases returned no rows. The disjoint cases all returned
only ID 100. The captured plans used the same index and operator chain
at size 3. The bounds and disjoint predicates remained in Seek Condition,
with no Residual Condition. The counts favor bounded traversal and a
separate counted entry for each interval in these plans. They also fit
one underlying cursor that issues a fresh seek at each interval boundary.
Managed Spanner reproduced the local Omni run on November 30 JST.
All 32 pairs matched on result rows, rows scanned, Seek Count, and the
captured plan fields. The managed read timestamp was 17:10:46 UTC on
November 29, and the Omni timestamp was 15:23:32 UTC on the same date.
The dedicated managed database was deleted, with NotFound on describe.[^review-profiles]

## Runtime and reproduction scope

The 707-profile suite ran on managed Spanner on November 29 JST across
five snapshots from 04:30:10 through 04:31:14 UTC, and on Omni on
November 28 JST. The paired ten-row model controls ran on November 29 JST.
The paired review controls used the same seed on November 30 JST.
All Omni runs used the same pinned `2026.r4-lts.3` Linux arm64 image.
The 707-profile suite uses optimizer versions 6, 7 and 9 on the original
fixture and version 9 for its synthetic sweeps. The initial comparison
and model-control suites use `AUTO_PARAMETER='AUTO'`. The review
controls use version 9 with `AUTO_PARAMETER='AUTO'` except for the LIMIT
replay with explicit `AUTO_PARAMETER='OFF'`.[^replay][^model-comparison][^review-profiles]

The fixture retains the exact SQL and seed data. Duplicate seed and DDL
groups were checked for equality before reuse in the single managed
database. Build the retained probe from the repository's `survey/`
directory using its pinned dependencies. To replay a ten-row suite, use
`model-controls/fixture.json` or `model-controls/review-controls/fixture.json`
as the embedded `fixture.json` when building the binary.[^probe]

```sh
evidence=../knowledge/research/runtime-verification/evidence/seek-prefix-units-20261129
scratch=$(mktemp -d)
cp "$evidence/probe.go.txt" "$scratch/probe.go"
cp "$evidence/fixture.json" "$scratch/fixture.json"
go build -o "$scratch/probe" "$scratch/probe.go"
```

For Omni, pass the complete image reference from the receipt as the
probe's sole argument. For managed Spanner, invoke the probe without
arguments with `SPANNER_EMULATOR_HOST` unset. Set `TEST_REAL_SPANNER_DATABASE`
to the full path of an empty, disposable GoogleSQL database and
`PROBE_OWNED_NAME` to its database ID. The ID must start with `sk29q-`
and end with 14 lowercase hexadecimal characters. The probe creates and
seeds the fixture objects inside that database. After the measured replay,
the dedicated database was deleted and a subsequent describe returned
NotFound.[^replay]

The comparison covers returned multisets and a projection of relational
operators, index and scan metadata, Seek Condition, Residual Condition and
Split Range. For ordered LIMIT, it checks which rows were returned. Wire
order, latency, full protobuf plan identity, distributed-split scaling and
general optimizer behavior are outside the comparison.

[^replay]: [Runtime and cleanup receipt](evidence/seek-prefix-units-20261129/receipt.json)
[^profiles]: [Paired measurements](evidence/seek-prefix-units-20261129/profiles.csv)
[^fixture]: [Reproduction fixture](evidence/seek-prefix-units-20261129/fixture.json)
[^plans]: [Representative PROFILE projections](evidence/seek-prefix-units-20261129/plan-examples.json)
[^probe]: [Go PROFILE probe](evidence/seek-prefix-units-20261129/probe.go.txt)
[^scan-operator]: [Official Scan properties and statistics](https://docs.cloud.google.com/spanner/docs/query-operators-leaf#scan)
[^model-fixture]: [Ten-row fixture and SQL](evidence/seek-prefix-units-20261129/model-controls/fixture.json)
[^model-comparison]: [Paired model-control evidence](evidence/seek-prefix-units-20261129/model-controls/comparison.json)
[^review-fixture]: [Model-discrimination SQL](evidence/seek-prefix-units-20261129/model-controls/review-controls/fixture.json)
[^review-profiles]: [Paired review-control profiles and cleanup receipt](evidence/seek-prefix-units-20261129/model-controls/review-controls/profiles.json)
