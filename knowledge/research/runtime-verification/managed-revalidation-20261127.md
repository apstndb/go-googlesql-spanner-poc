---
type: Research Note
title: Managed Spanner query limits, graph casts and array-partitioned search indexes
description: A November 27 comparison of managed Spanner, two Omni releases and Emulator covering search-index DDL, graph predicates, UUID keys, queue transactions and query limits in both managed dialects.
tags: [managed-spanner, spanner-omni, emulator, runtime-verification, search-index, gql, quotas]
status: draft
sources:
  - id: measurements
    resource: evidence/managed-recheck-20261127/receipt.json
    title: Query boundaries, catalog hashes, runtime identities and source comparisons
  - id: cases
    resource: evidence/managed-recheck-20261127/fixture-results.json
    title: Per-case results on each tested engine
  - id: fixture
    resource: evidence/managed-recheck-20261127/fixtures.json
    title: Exact fixture SQL, transaction boundaries and prerequisites
  - id: previous
    resource: googlesql-release-deltas-20261125.md
    title: November 25 managed baseline and outstanding GoogleSQL reference cases
  - id: mirror
    resource: https://github.com/apstndb/spanner-docs-mirror/compare/53b1cf924b4243d286afaeb9ae6d0a76b3d12fd2...46b8963129284d8e41bd6f08beccc3ea56e43dad
    title: Two documentation commits since the November 25 evening observation
---

# Managed Spanner query limits, graph casts and array-partitioned search indexes

On November 27, managed GoogleSQL executed the newly documented search index partitioned by array elements. It also converted graph nodes, edges and paths directly to JSON. The node and path casts had returned `Unimplemented` in the October 10 test. Both managed SQL dialects accepted 10,000 individual parameters. These observations cover one regional Enterprise trial instance. [Measurements](evidence/managed-recheck-20261127/receipt.json) · [October graph controls](managed-json-comparison-and-change-streams-20261010.md#cast-as-json)

## Search indexes and DDL reconstruction

Four albums included two matching rows with overlapping tracks, one row with a different search term, and one with an empty track list. Managed GoogleSQL accepted the following index. With the index forced, `ARRAY_INCLUDES` returned IDs `[1]` for the first track and `[1,2]` for the second. With both tracks as input, `ARRAY_INCLUDES_ANY` returned `[1,2]` and `ARRAY_INCLUDES_ALL` returned `[1]`. Each matched the corresponding base-table control. Omitting the partition predicate made the forced index unusable. A separate stored `ARRAY_TRANSFORM` of a repeated proto field produced the expected product names. The forced search and base control both returned ID 1. [Partitioning guide](https://docs.cloud.google.com/spanner/docs/full-text-search/partition-search-index) · [Inputs and controls](evidence/managed-recheck-20261127/fixtures.json)

```sql
CREATE SEARCH INDEX AlbumsByTrack ON Albums(Tokens)
UNNEST(Tracks) AS Track PARTITION BY Track
```

Omni `2026.r4-lts.3` and `2026.r5.2` rejected the GoogleSQL clause with `Unimplemented`. Emulator `1.5.59` rejected it at `UNNEST` during parsing. In PostgreSQL, all four targets created the plain search index using a `VIRTUAL HIDDEN` token column and rejected its repeated-value variant. Managed and Omni explicitly identified the unsupported clause. [Per-engine results](evidence/managed-recheck-20261127/fixture-results.json)

Managed exported the original SQL through `GetDatabaseDdl`. Its `INDEXES.SEARCH_UNNEST` value was `["Tracks Track"]`. In `INDEX_COLUMNS`, the token column had ordinal 1 with SQL NULL ordering, and the partition alias had ordinal 2 with `ASC`. The standalone survey converter at `cc478ca` treats columns with no ordering as stored columns. Applying its two reconstructed definitions under unused index names failed in both cases. [Index comparator and SQL](evidence/managed-recheck-20261127/receipt.json) · [Converter at the time](https://github.com/apstndb/spanalyzer/blob/cc478ca14e6abcb1d96aa27c6d259e9fb22c1392/survey/astconv/to_ast_index.go)

| Original index | Reconstructed portion after the index name | Managed response on replay |
| --- | --- | --- |
| `AlbumsByTrack` above | `ON Albums(Track) STORING (Tokens) PARTITION BY Track` | `FailedPrecondition`. The base table has no column named `Track`. |
| `AlbumsPlain ON Albums(Tokens)` | `ON Albums() STORING (Tokens)` | `InvalidArgument`. The index specifies no key columns. |

The independent memefish v0.9.0 parser accepted the plain DDL and rejected the array-partitioned DDL at `UNNEST` in both `ParseDDL` and `ParseStatement`. The v0.9.0 tag and the parser repository head both resolved to `da2ddfd`. The standalone survey converter at `cc478ca` used memefish v0.8.1. The later adoption of v0.9.0 leaves the parser rejection at `UNNEST` in place. A search through the titles and bodies of 184 issues and 316 PRs across all states found no item specific to this clause. Existing items cover general search-index syntax and named schemas. [Parser checks](evidence/managed-recheck-20261127/receipt.json) · [Search-index parser](https://github.com/cloudspannerecosystem/memefish/blob/da2ddfdd6277527f9dc2a54b87221579a9b18abe/parser.go#L4414-L4457) · [General syntax issue](https://github.com/cloudspannerecosystem/memefish/issues/108) · [Named-schema PR](https://github.com/cloudspannerecosystem/memefish/pull/334)

A local survey prototype reproduced both original managed `GetDatabaseDdl` strings byte for byte from the captured metadata. A live `LoadSchema` test of the prototype then rebuilt four ordinary indexes on each of Omni `2026.r4-lts.3`, Omni `2026.r5.2` and Emulator `1.5.59`. All 12 matched their engine's canonical DDL before and after reapplication under new names. The fixtures covered two token columns with `STORING`, a scalar partition, a descending sort and their combination. Omni stored `["Rank"]` in `SEARCH_ORDER_BY` for both sort directions and exposed `DESC` in `INDEX_COLUMNS.COLUMN_ORDERING`. The managed array case uses the original service receipt for comparison. The [prototype implementation](https://github.com/apstndb/spanalyzer/commit/e6a02c37ae31ba37dfee0016fb3d0a73fdf87222) is on a separate branch. The converter on `main` at `14021a9` still uses the classification shown in the failure table above. [Replay DDL and results](evidence/managed-recheck-20261127/search-index-replay.json)

## Graph behavior

The fixture has nodes 1, 2 and 3, with a single edge from 1 to 2. Managed reproduced the October `GRAPH_TABLE` node and path query shapes with only the graph name changed. Both casts succeeded. Their full decoded JSON values matched `TO_JSON` for the three nodes and the one path. Direct GQL returned equal JSON for the matched node, edge and path as well. [October producer](evidence/docs-diff-20261010/graph-controls.go.txt) · [Decoded value comparisons](evidence/managed-recheck-20261127/receipt.json)

| GoogleSQL probe | Managed | Both Omni images | Emulator 1.5.59 |
| --- | --- | --- | --- |
| `CAST(node/edge/path AS JSON)` | All three succeeded | All three returned `Unimplemented` | Node and edge rejected. Path succeeded. |
| `TO_JSON(node/edge/path)` | All three succeeded | All three succeeded | Node and edge rejected. Path succeeded. |
| `IS SOURCE OF` / `IS DESTINATION OF`, with one NULL operand | Both returned FALSE. Negations returned TRUE. | Same | Standalone positive predicates returned `Unimplemented`. |

Two controls established the NULL input independently on managed and Omni. Node 3 had no outgoing edge. A second optional match supplied a NULL node alongside a real edge. The matched source and destination predicates both returned TRUE. The upstream GoogleSQL reference expects NULL for `IS SOURCE OF` with either one of those operands NULL. The Spanner operator page lists three possible results without specifying that truth table. [Reference cases](https://github.com/google/googlesql/blob/a09b0bd95dd55dba9478eb8f20a3971bc9e30b70/googlesql/compliance/testdata/graph_table.test#L1175-L1218) · [Spanner operators](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/operators#is_source_predicate)

All four targets accepted duplicate intermediate `WITH` aliases when the result returned an unrelated constant. Referring to the duplicate name raised an ambiguity error. Distinct aliases returned 3 and 99. `MATCH ANY` succeeded and `MATCH ANY 2` failed on all four. The analytic `MAX(1) OVER ()` control itself failed, so the combined case could not isolate an interaction with path selection. [Fixture results](evidence/managed-recheck-20261127/fixture-results.json)

## Managed query limits

| Form | 10,000 | 10,001 |
| --- | --- | --- |
| Individually bound integers, spread across two lists | TRUE in both dialects | Parameter-count error in both |
| Inline `IN (...)` values, also PostgreSQL `= ANY(ARRAY[...])` | TRUE in both dialects | List-length error in both |
| A single bound integer array | TRUE in both dialects | TRUE in both dialects |

The target value was the final element. An empty bound array returned FALSE. PostgreSQL also limits casts per statement. Adding `::bigint` to every placeholder failed at the tested sizes of 9,999 and above. Removing those explicit casts while keeping the same Go `int64` bindings exposed the parameter-count boundary. The maximum size of a bound array was not measured. [Published query limits](https://docs.cloud.google.com/spanner/quotas#query-limits) · [Reproducible query generator](evidence/managed-recheck-20261127/quota.go.txt)

## Timestamp range scans in Omni

On Omni `2026.r4-lts.3` with optimizer version 9, shortening the seekable
prefix of `(Status, UpdatedAt DESC, Id DESC)` reduced seeks while preserving
all ordered results. Each variant used the same covering index and
`LIMIT 100`. The fixture had 128 timestamps with 64 rows at each timestamp
and zero deleted rows. [Fixture, conditions and measured counts](evidence/managed-recheck-20261127/seek-prefix-omni.json)

| Predicate after Status equality | Default seeks / rows scanned | Size 2 | Size 3 |
| --- | ---: | ---: | ---: |
| Timestamp range with an Id cursor at its boundary | 6 / 100 | 1 / 158 | 6 / 100 |
| Timestamp range and sparse Id list | 1 / 6,400 | 1 / 6,400 | 401 / 3 |
| Timestamp range and dense Id lower bound | 1 / 100 | 1 / 100 | 4 / 100 |

For the cursor query, the displayed `Seek Condition` included Id at both
explicit sizes. The scan counters still showed a different access pattern.
In the two separate suffix-filter queries, Id appeared as a
`Residual Condition` at size 2 and as part of the `Seek Condition` at size 3.
The sparse case shows why seek count and rows scanned must be read together.
A single PROFILE execution per variant establishes these counts. Latency
comparisons need repeated runs on representative managed data, including the
effects of deleted rows. [Hint definition](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#table-hints) · [Scan counters](https://docs.cloud.google.com/spanner/docs/query-operators-leaf)

## Timestamp pagination in managed Spanner

Managed GoogleSQL on a regional Enterprise instance in Tokyo reproduced
Omni's pagination counts with optimizer version 9. The covering index key
was `(Status, UpdatedAt DESC, Id DESC)`. The cursor was
`(2020-01-01T00:01:40Z, 6406)` and the page size was 100. All 324 measured
executions returned the same 100 rows in the expected order. Each phase used
a strong read-only snapshot and 18 measured rounds per mode after warmup.
Six permutations balanced the order of the three hints. Server times came
from PROFILE and client times came from NORMAL through full result
consumption. Each time cell shows p50 / p90 in milliseconds.
[Exact fixture, plan conditions and timings by round](evidence/managed-recheck-20261127/seek-prefix-managed.json)

| Stage | Seekable key size hint | Seeks | Live rows scanned | Deleted rows scanned | Server ms | Client ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| No deletes | None | 6 | 100 | 0 | 0.73 / 11.03 | 13.94 / 24.76 |
| No deletes | 2 | 1 | 158 | 0 | 0.62 / 28.71 | 13.17 / 28.64 |
| No deletes | 3 | 6 | 100 | 0 | 0.75 / 11.24 | 11.69 / 25.57 |
| 90,000 deletes beyond the cursor | None | 6 | 100 | 0 | 0.62 / 9.38 | 12.34 / 30.33 |
| 90,000 deletes beyond the cursor | 2 | 1 | 158 | 90,000 | 11.47 / 32.28 | 24.37 / 34.16 |
| 90,000 deletes beyond the cursor | 3 | 6 | 100 | 0 | 0.62 / 0.74 | 12.45 / 27.70 |
| 90,000 further deletes inside the time range | None | 6 | 100 | 90,000 | 11.10 / 58.53 | 24.88 / 73.92 |
| 90,000 further deletes inside the time range | 2 | 1 | 158 | 180,000 | 22.73 / 162.72 | 52.62 / 283.10 |
| 90,000 further deletes inside the time range | 3 | 6 | 100 | 90,000 | 11.23 / 70.70 | 24.61 / 63.59 |

With no deletes, size 2 reduced seeks from six to one and read 58 extra live
rows. The paired server median improved by 0.095 ms. Client latency varied,
with a higher p90 at size 2. The experiment found no consistent latency
improvement for that stage.

Next, 90,000 extra rows were inserted and deleted at the cursor timestamp
with IDs excluded by the cursor. Size 2 scanned those deleted rows, and its
median server time rose to 11.47 ms versus 0.62 ms without the hint. A
further 90,000 rows were inserted and deleted one second inside the time
range. Every variant scanned this second group. Size 2 still scanned the
first group as well, for 180,000 deleted rows in total, and had a 52.62 ms
client median versus 24.88 ms without the hint. The live count was 8,192
after each deletion. The fixture database was dropped and returned
`NotFound`.

The displayed `Seek Condition` included the ID boundary for all variants
in all three phases. Yet the scan counters show that the shorter prefix
read through the deleted keys at that boundary. For this pagination shape,
use the measured seek and scan counts together when deciding whether to
shorten the prefix. These timings cover one instance with synthetic data
and a single client. [Deleted-row behavior](https://docs.cloud.google.com/spanner/docs/query-tuning#deleted_rows)

### 2026-11-28 density and subsecond controls

The follow-up varied two factors independently in the tied-time layout:
8, 64 or 256 IDs at each timestamp and 17, 129 or 513 timestamps including
the cursor timestamp. All IDs were unique. Six more cohorts kept the span
at 129 nominal seconds and spread the same 8, 64 or 256 rows/s uniformly
within each second, with one or four IDs at each exact timestamp. All
conditions used the same covering index and `LIMIT 100`, and started at
the seventh ID in the final nominal second. Each cohort occupied a
distinct `Status` prefix. The table held 300,776 live rows in total after
deletions. [DDL, fixture parameters and all measurements](evidence/managed-recheck-20261127/seek-prefix-managed-matrix.json)

Each cohort was measured with zero, 100 and 1,000 newly deleted keys.
For tied timestamps the deleted IDs were beyond the cursor at its precise
timestamp. For subsecond cohorts the deleted keys were spread across the
time range of the first page. Thus the zero-delete cases isolate the
distribution change. The delete cases also change where the deleted keys
fall relative to the cursor. All 5,670 measured queries returned the expected
ordered page. Each hint ran 12 PROFILE and 30 NORMAL rounds per condition,
using six permutations and one strong read-only snapshot per condition.

Client p50 in milliseconds below is **default / size 2 / size 3**. Bold
means that a variant beat both alternatives in at least 25 of 30 paired
NORMAL rounds with a paired median advantage of at least 1 ms. The
receipt also records server p50/p90, client p90 and the paired differences.

| Nominal seconds | IDs per second | IDs per exact timestamp | No deletes | 100 deletes | 1,000 deletes |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 17 | 8 | 8 | 14.31 / 14.79 / 14.30 | 13.62 / 14.01 / 14.12 | 14.04 / 14.53 / 13.81 |
| 129 | 8 | 8 | 13.79 / 14.27 / 13.82 | 14.33 / 14.05 / 14.19 | 13.55 / 14.08 / 14.19 |
| 513 | 8 | 8 | 14.24 / 14.03 / 13.88 | 14.72 / 14.24 / 14.62 | 14.67 / 14.73 / 14.44 |
| 17 | 64 | 64 | 13.24 / 13.21 / 13.67 | 14.06 / 13.95 / 14.27 | 14.39 / 14.06 / 14.12 |
| 129 | 64 | 64 | 14.03 / 13.81 / 14.18 | 14.72 / 13.88 / 13.53 | 14.02 / 13.52 / 14.32 |
| 513 | 64 | 64 | 13.60 / 13.97 / 13.63 | 14.88 / 14.53 / 14.52 | 13.81 / 14.15 / 14.00 |
| 17 | 256 | 256 | 13.56 / 13.40 / 13.82 | 13.72 / 13.80 / 14.32 | 14.17 / 14.07 / 14.00 |
| 129 | 256 | 256 | 13.57 / 13.89 / 14.06 | 13.11 / 13.97 / 13.42 | 13.04 / 13.83 / 13.59 |
| 513 | 256 | 256 | 13.89 / 14.40 / 14.51 | 13.60 / 14.39 / 14.01 | 14.05 / 13.90 / 14.04 |
| 129 | 8 | 1 | 13.81 / 13.90 / 14.34 | 14.55 / 14.21 / 13.83 | 17.03 / **13.33** / 17.10 |
| 129 | 64 | 1 | 14.64 / 14.08 / 13.85 | 14.40 / 13.91 / 14.01 | 16.38 / 13.45 / 16.51 |
| 129 | 256 | 1 | 13.59 / 14.25 / 14.01 | 14.75 / 14.23 / 14.78 | 16.95 / **13.99** / 16.67 |
| 129 | 8 | 4 | 13.82 / 14.23 / 14.12 | 14.38 / 13.81 / 13.98 | 16.95 / **14.12** / 16.36 |
| 129 | 64 | 4 | 14.58 / 13.60 / 13.70 | 14.02 / 14.52 / 14.54 | 16.69 / 14.02 / 16.82 |
| 129 | 256 | 4 | 14.28 / 14.95 / 13.77 | 14.58 / 13.89 / 14.60 | 16.86 / **14.00** / 16.09 |

With tied timestamps the three time spans produced the same scan counts
at a given density. The fixed page consumed only the first few timestamp
groups. Size 2 scanned slightly more live rows at 8 IDs per timestamp and
250 extra at 256. Only size 2 traversed the deleted keys beyond the cursor.
Client results did not separate the three variants under the stated screen.
At 256 IDs per exact timestamp and 1,000 deletes, size 3 beat size 2
in all three spans under the PROFILE screen. The default also beat size 2
at 513 timestamps. The default and size 3 had the same scan counts.

| Placement | IDs/s | IDs per exact timestamp | Seek count from zero to 1,000 deletes (default / 2 / 3) | Live rows at 1,000 deletes | Deleted rows at 1,000 deletes |
| --- | ---: | ---: | --- | --- | --- |
| Tied | 8 | 8 | 26 / 1 / 26 → 26 / 1 / 26 | 100 / 102 / 100 | 0 / 1,000 / 0 |
| Tied | 64 | 64 | 6 / 1 / 6 → 6 / 1 / 6 | 100 / 158 / 100 | 0 / 1,000 / 0 |
| Tied | 256 | 256 | 4 / 1 / 4 → 4 / 1 / 4 | 100 / 350 / 100 | 0 / 1,000 / 0 |
| Within each second | 8 | 1 | 202 / 1 / 202 → 2,202 / 1 / 2,202 | 100 / 101 / 100 | 1,000 / 1,000 / 1,000 |
| Within each second | 8 | 4 | 52 / 1 / 52 → 2,052 / 1 / 2,052 | 100 / 102 / 100 | 1,000 / 1,000 / 1,000 |

With subsecond times, all three variants scanned the deleted keys within
the first page. Size 2 held at one seek, while the other variants made
roughly two additional seeks per deleted key in this fixture. At 1,000
deletes, PROFILE server p50 ranged from 0.69 to 0.95 ms with size 2 and from
2.75 to 3.56 ms for default or size 3 across the six cohorts. End-to-end size 2
cleared the paired comparison screen for both alternatives in these cohorts:
8 IDs/s with 1 per exact timestamp, 256 IDs/s with 1 per exact timestamp, 8 IDs/s with 4 per exact timestamp, 256 IDs/s with 4 per exact timestamp. Size 2 beat the default in all six 1,000-delete subsecond
cohorts under that screen. At 100 deletes size 2 beat both alternatives in
three of six PROFILE comparisons. No hint cleared the client screen in
a zero- or 100-delete cohort. The PROFILE screen requires 11 of 12 paired
rounds and a 0.25 ms paired median advantage.
The benchmark used synthetic, evenly spaced arrivals and a single client.
The temporary database returned `NotFound` after deletion.
[Seek counts and timing definitions](https://docs.cloud.google.com/spanner/docs/query-operators-leaf) · [Deleted-row behavior](https://docs.cloud.google.com/spanner/docs/query-tuning#deleted_rows)

### 2026-11-28 deleted-key placement and break-even sweep

Three Status prefixes held identical live data relative to the cursor:
8,256 rows over 129 seconds, with 64 distinct timestamps per second.
All live timestamps were unique within each prefix. The forced index,
cursor position and 100-row page were fixed. Each prefix received
0, 10, 30, 100, 200, 300, 500, 750, 1,000 and then 2,000 cumulative deleted
keys at one of three placements:

- Later timestamps outside the cursor's time bound.
- The exact cursor timestamp with IDs above the cursor. This creates a tie
  only in the deleted keys.
- Distinct offsets within the time span of the first page.

The placement order rotated at each count. Within each of the 30
conditions the three hints used a single strong read-only snapshot and
six running-order permutations. Each variant had 18 PROFILE and 36 NORMAL
samples after warmup. All 4,860 measured queries returned the same
relative 100-row page. PROFILE supplied server time and scan counters.
NORMAL supplied client time through consumption of all rows. [Reproduction and measurements](evidence/managed-recheck-20261127/seek-prefix-managed-placement.json)

All latency cells are p50 milliseconds in **default / size 2 / size 3** order.

| Deleted keys | Later than cursor client | Exact cursor client | Inside page client | Inside page server |
| ---: | ---: | ---: | ---: | ---: |
| 0 | 12.77 / 12.24 / 13.13 | 12.88 / 12.51 / 13.37 | 13.10 / 12.54 / 15.54 | 0.91 / 0.62 / 0.93 |
| 10 | 12.82 / 12.40 / 12.72 | 13.27 / 12.71 / 13.23 | 13.81 / 13.49 / 13.11 | 0.93 / 0.58 / 0.90 |
| 30 | 12.57 / 12.12 / 12.33 | 12.49 / 12.74 / 12.63 | 12.87 / 12.63 / 12.98 | 0.96 / 0.59 / 1.02 |
| 100 | 12.29 / 12.63 / 13.26 | 11.95 / 12.47 / 12.96 | 12.86 / 13.18 / 13.12 | 1.14 / 0.61 / 1.12 |
| 200 | 12.21 / 12.21 / 12.51 | 13.06 / 12.84 / 13.45 | 12.72 / 12.04 / 13.60 | 1.42 / 0.67 / 1.37 |
| 300 | 13.48 / 13.28 / 13.02 | 12.75 / 12.78 / 12.39 | 13.71 / 12.48 / 13.96 | 1.70 / 0.69 / 1.68 |
| 500 | 12.34 / 12.51 / 12.55 | 12.64 / 12.64 / 12.57 | 15.10 / 14.16 / 14.75 | 2.13 / 0.73 / 2.12 |
| 750 | 12.56 / 13.07 / 12.24 | 12.71 / 12.30 / 12.87 | 14.64 / 12.64 / 14.69 | 2.83 / 0.88 / 2.77 |
| 1,000 | 12.40 / 11.72 / 12.54 | 13.12 / 12.57 / 12.79 | 16.73 / 13.59 / 15.70 | 3.37 / 0.88 / 3.42 |
| 2,000 | 13.23 / 12.79 / 13.20 | 14.52 / 14.18 / 14.02 | 17.96 / 13.42 / 17.86 | 5.96 / 1.26 / 5.77 |

At 2,000 inserted and deleted keys, all counters retained the following
values across the measured rounds. Counts are in the same variant order.

| Placement | Seek count | Live rows scanned | Deleted rows scanned |
| --- | ---: | ---: | ---: |
| Later than the cursor time | 202 / 1 / 202 | 100 / 101 / 100 | 0 / 0 / 0 |
| At the cursor time with excluded IDs | 202 / 1 / 202 | 100 / 101 / 100 | 0 / 2,000 / 0 |
| Within the first page | 4,202 / 1 / 4,202 | 100 / 101 / 100 | 2,000 / 2,000 / 2,000 |

When deleted keys fell within the page, size 2 met the server-time
screen against both alternatives at every count, including zero.
With no deletes it took 0.62 ms server p50 versus 0.91 ms by default.
The client p50 was lower for size 2 at 200, 300, 500 and 750 deletes.
The first tested count that met the paired client screen against both
alternatives was 1,000, followed by 2,000. At 1,000 deletes size 2 won
33 of 36 client rounds against the default and 32 of 36 against size 3.
At 750 it won 26 and 28 rounds, respectively. Thus the observed crossover
for a repeatable client advantage lies between the tested 750 and
1,000 counts under this screen. This interval does not establish an
exact breakpoint between these observations.

The plan reported 202, 2,202 and 4,202 seeks for default and size 3
at zero, 1,000 and 2,000 in-page deletes. Size 2 reported one seek
throughout, and all three variants scanned the same deleted rows.
Later-than-cursor timestamps added no deleted scans. At the exact cursor
timestamp, only size 2 scanned the excluded deleted IDs. Neither outside
placement yielded a client-time winner through 2,000 deletes under the
paired screen. The earlier 90,000-delete boundary test illustrates how
that additional scan work can dominate at larger volumes.

The latency screen requires a paired median advantage of at least 0.25 ms
and at least 16 of 18 faster PROFILE rounds, or at least 1 ms and 29 of 36
faster NORMAL rounds for client time. The thresholds describe this fixture
and client. The compact receipt contains p90, paired differences and plan
conditions for every tested count.

The live timestamps in the sweep were synthetic. In a separate control,
two rows written in one managed commit received the same
`allow_commit_timestamp` value, and a second sequential commit returned a
different value. Spanner generates commit timestamps at microsecond
granularity and permits ties across transactions that write disjoint
fields. For the tested cursor predicate, even unique live timestamps
produced additional seeks with the full key. These counts describe this
optimizer and plan shape. The fixture database was deleted and returned
`NotFound`. [Commit timestamp rules](https://docs.cloud.google.com/spanner/docs/commit-timestamp) · [Scan metrics](https://docs.cloud.google.com/spanner/docs/query-operators-leaf)

### 2026-11-28 zero-delete page-size controls

The managed measurements already show a server effect without deleted
rows. In the three zero-delete cohorts of the placement sweep, the default
and size 3 performed 202 seeks and read 100 live rows. Size 2 performed one
seek and read 101 live rows. Median server time was 0.90–0.92 ms without
the hint and 0.63–0.70 ms at size 2. The three cohorts did not clear the
client comparison screen. The extra read was the cursor row. [Managed measurements](evidence/managed-recheck-20261127/seek-prefix-managed-placement.json)

The follow-up varied the page size locally on Omni `2026.r4-lts.3`.
It kept the covering index, the arrival rate at 64 IDs/s, and the total
live rows per Status prefix at 8,256. Only the number of IDs sharing an
exact timestamp and `LIMIT` varied. Every comparison used the same
expected ordered page, and every profile reported zero deleted scans.
The columns below show **default / size 2 / size 3**. Time values are
medians in milliseconds. [Exact fixture and measurements](evidence/managed-recheck-20261127/seek-prefix-no-deletes-omni.json)

| IDs per exact timestamp | LIMIT | Seek count | Live rows scanned | Server p50 | Client p50 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 100 | 202 / 1 / 202 | 100 / 101 / 100 | 0.42 / 0.29 / 0.38 | 1.87 / 1.70 / 2.01 |
| 1 | 500 | 1,002 / 1 / 1,002 | 500 / 501 / 500 | 0.84 / 0.45 / 0.84 | 3.03 / 2.53 / 2.85 |
| 1 | 1,000 | 2,002 / 1 / 2,002 | 1,000 / 1,001 / 1,000 | 1.36 / 0.68 / 1.40 | 3.55 / 2.71 / 3.72 |
| 1 | 2,000 | 4,002 / 1 / 4,002 | 2,000 / 2,001 / 2,000 | 2.33 / 1.00 / 2.40 | 5.51 / 3.69 / 4.77 |
| 4 | 100 | 52 / 1 / 52 | 100 / 102 / 100 | 0.29 / 0.26 / 0.28 | 1.58 / 1.63 / 1.72 |
| 4 | 500 | 252 / 1 / 252 | 500 / 502 / 500 | 0.55 / 0.43 / 0.54 | 2.24 / 2.08 / 2.23 |
| 4 | 1,000 | 502 / 1 / 502 | 1,000 / 1,002 / 1,000 | 0.86 / 0.66 / 0.87 | 2.96 / 2.75 / 3.08 |
| 4 | 2,000 | 1,002 / 1 / 1,002 | 2,000 / 2,002 / 2,000 | 1.41 / 1.06 / 1.43 | 4.75 / 4.44 / 4.60 |
| 64 | 100 | 6 / 1 / 6 | 100 / 158 / 100 | 0.32 / 0.34 / 0.31 | 2.00 / 1.88 / 1.88 |
| 64 | 500 | 18 / 1 / 18 | 500 / 558 / 500 | 0.42 / 0.43 / 0.43 | 2.02 / 2.08 / 2.22 |
| 64 | 1,000 | 34 / 1 / 34 | 1,000 / 1,058 / 1,000 | 0.60 / 0.59 / 0.59 | 2.79 / 2.72 / 2.75 |
| 64 | 2,000 | 66 / 1 / 66 | 2,000 / 2,058 / 2,000 | 1.03 / 0.98 / 1.01 | 4.13 / 4.09 / 4.33 |

With one ID per timestamp, increasing the page from 100 to 2,000 made
the default seek count grow from 202 to 4,002, while size 2 still used
one seek and read just one extra live row. At 2,000 rows the client
time for size 2 was lower in all 12 paired rounds against the default
and in 11 of 12 against size 3. With 64 IDs sharing one
timestamp, the default needed only 66 seeks at the 2,000-row limit and
size 2 read 58 extra live rows. The latency differences were smaller.

A timestamp-only cursor had one seek at every limit in the unique-time
control. The full cursor and this control return the same rows under
that fixture's uniqueness and cursor assumptions. Real batches can
share a commit timestamp, which makes the ID condition necessary in
general. This control shows that adding the ID branch to the cursor
predicate can change how the scan advances even if there is only one
live row per timestamp. `Seek Count` measures operator lookups. It does
not by itself measure disk reads. [Spanner scan statistics](https://docs.cloud.google.com/spanner/docs/query-operators-leaf)

The strongest zero-delete candidate is an ordered, covering page with
many distinct timestamps and little extra work after shortening the
seekable prefix. Larger pages or many repeated page requests can make
that work visible in latency or CPU. A selective suffix can instead
skip useful amounts of data, and the best choice then depends on
the eligible row density within the time range. The larger-page timing
sweep is local Omni evidence. The managed result directly covers
`LIMIT 100`. [Scattered seeks and sequential reads](https://docs.cloud.google.com/spanner/docs/query-execution-plans#sequential-scan-versus-scattered-seeks)

### 2026-11-28 what Seek Count measures

The documented counter belongs to the Scan operator and counts its lookup
or seek operations. It can increment when an interval or point lookup
returns no rows. A published plan can also omit the counter. In these
measurements a simple primary-key equality used a Scan with an equality
Seek Condition and one execution, with no Seek Count field. The
`GENERATE_ARRAY` form used a distributed apply and its target scan ran
five times without publishing Seek Count. Track a missing counter as
unknown and inspect the scan's execution count and access path.
[Scan operator statistics](https://docs.cloud.google.com/spanner/docs/query-operators-leaf#scan)

Managed GoogleSQL in Tokyo and Omni `2026.r4-lts.3` matched on 76 cases,
each run three times per engine in PROFILE with optimizer version 9.
The table below uses a single `INT64` primary key. Dense holds 0 through
63 and Sparse holds the even values. There were no deleted rows.
[SQL, parameters, row checks and scan stats](evidence/managed-recheck-20261127/seek-count-discrete.json)

| Table and predicate | Rows returned | Seek Count |
| --- | ---: | ---: |
| Dense, `K = 10` | 1 | Missing |
| Dense, `K BETWEEN 10 AND 10` | 1 | 1 |
| Dense, `K BETWEEN 10 AND 14` | 5 | 1 |
| Dense, `K IN UNNEST(@ks)` with 10, 11, 12, 13, 14 | 5 | 1 |
| Dense, the same array set with duplicates and permuted order | 5 | 1 |
| Dense, array with 10, 12, 14, 16, 18 | 5 | 5 |
| Dense, two disjoint five-key BETWEEN ranges | 10 | 2 |
| Dense, array with 80, 82, 84 | 0 | 3 |
| Sparse, `K BETWEEN 10 AND 18` | 5 | 1 |
| Sparse, array with every integer from 10 through 18 | 5 | 1 |
| Sparse, array with the five existing even keys from 10 through 18 | 5 | 5 |

The sparse comparison returns exactly the same five ordered rows. The
array including four absent odd keys can still use a contiguous range.
Storage gaps are compatible with scanning one interval. The array with
only even values has five separated key intervals. The observed counts
are consistent with merging adjacent integer ranges before scanning.
Neither result cardinality nor array length describes the counter.

Adding a lower key can change how a leading range is traversed. On
`(S, K DESC, Id DESC)`, the `S = 2` group has four IDs at each K. Every
query below also filters `Id = 1` and returns nine rows.

| Predicate on K | Seekable size | Seek Count | Scanned rows | Id condition |
| --- | ---: | ---: | ---: | --- |
| `BETWEEN 10 AND 18` | Default | 1 | 33 | Residual |
| `BETWEEN 10 AND 18` | 3 | 19 | 9 | Seek |
| `IN UNNEST(@ks)`, enumerating 10 through 18 | Default | 19 | 9 | Seek |
| `IN UNNEST(@ks)`, same values | 2 | 1 | 33 | Residual |

On the sparse composite prefix, size 3 used 11 seeks for the five
existing K groups, even though the predicate covered nine integer
values. In the cursor shape with a discrete K and 12 returned rows,
size 3 used 24 seeks for one ID per K and eight seeks for four IDs per
K. Size 2 used one seek in both. These counts depend on the visited
prefixes as well as the predicate. The six forced-size-3 controls
that constrain only S and K returned `InvalidArgument` on both engines.

Sections 4.1–4.3 of *Spanner: Becoming a SQL System* distinguish
distribution, seek and lock ranges. The paper describes successive key
extraction as correlated scans. At runtime a shared filter tree computes
intersections at AND nodes and unions at OR nodes, using the known
prefix to prune branches. Figure 4 specifically merges adjacent integer
points 1 and 2 into one range. The paper also describes enumerating
small integer intervals, and consulting the stored prefixes when a
range is not suitable for enumeration. This explains why a logical
range, a later key's bound and a storage scan can have different units.

The discrete compound-key results are consistent with the paper's
prefix-walk model. A plausible interpretation of 19 seeks for nine
groups is that the scan advances between K groups and also seeks to
the requested Id within each group. The paper does not define which
iterator calls contribute to the current counter. Treat the observed
numerical pattern as specific to the tested access path. Seek Count
cannot be used as a disk I/O or RPC count.
[Paper, sections 4.1–4.3 and figures 3–4](https://research.google/pubs/spanner-becoming-a-sql-system/)

The managed fixture was dropped and returned `NotFound`. The Omni
container terminated successfully.

### 2026-11-28 separating K-prefix visits from exhaustion

The follow-up ran 206 statement and parameter combinations twice in
PROFILE on managed GoogleSQL and Omni LTS.3. Both engines matched for
the captured counters, plan shape and ordered results. A separate
132-case Omni control varied which suffix keys were missing. All
queries fixed S on the same `(S, K DESC, Id DESC)` table. The main
controls force `SEEKABLE_KEY_SIZE=3` and apply `Id=1`. The IN variant in
the first two tables binds every integer in the BETWEEN interval.
[All fixtures and counters](evidence/managed-recheck-20261127/seek-count-prefix-factor.json)

| Integers in the interval | Existing K groups | Seeks with no LIMIT, in both forms |
| ---: | ---: | ---: |
| 9 | 0, 1, 3, 9 | 1, 3, 7, 19 |
| 5, 9, 64, 4,096 | 3 | 7 at each width |

The count after exhausting the bounded range was twice the number of
existing matching K groups plus one. Moving all three K groups off
the bounds or removing the rows just outside the interval left the
count at seven. Both controls separate the width of the SQL interval
from the number of groups visited and show that an out-of-range
sentinel is unnecessary for the final increment.

| Existing K groups | Matching Id rows per group | LIMIT | Seeks |
| ---: | ---: | --- | --- |
| 9 | 1 | 1, 2, 9 | 2, 4, 18 |
| 9 | 1 | 10 or omitted | 19 |
| 3 | 2 | 1, 2, 3, 6 | 2, 2, 4, 6 |
| 3 | 2 | 7 or omitted | 7 |

At a LIMIT that was satisfied, the final increment was absent, even
when the limit equaled the total matches. LIMIT zero removed the
storage Scan. The two-ID control used `Id BETWEEN 1 AND 2`. It shows
that the paired increments track K-group traversal. Two qualifying
rows from one group can be emitted without another seek. This supports two positionings per visited
group plus one exhaustion check on these range plans. It does not
establish the exact internal calls.

The missing-suffix cases constrain the interpretation further.
With nine K groups, omitting Id=1 from the three highest K values left
six results and 17 seeks on both engines. Omitting Id=1 everywhere
also left 17 seeks and zero results. In the Omni position controls,
omitting the wanted suffix only at an interior or final group left
the aggregate at 19. Omitting it at the first group reduced the
aggregate to 17 only when that group was at the upper K bound and its
remaining Id values sorted before 1. Moving the group inward or
giving it only Id=0 restored 19. This is consistent with a starting
bound on the compound key skipping an entire group before the normal
per-group traversal. The instrumentation behind the counter remains
undocumented.

The official range-lookup guidance addresses lists of known keys.
One BETWEEN range expresses contiguous values, while an array
parameter preserves a non-adjacent set and lets a lookup skip the
gaps. It also avoids rewriting a large set as many OR parameters.
In the width-4,096 fixture with just three separated K values, binding
only those three used three seeks with size 3, compared with seven for
BETWEEN or the all-values IN array. That comparison returns the same
rows on this fixture because no other K values exist. If those gaps
can contain qualifying rows, BETWEEN and the sparse lookup select
different results.

Contiguity on K alone does not guarantee a contiguous composite
range once Id is constrained. On the dense nine-group case the two
forms both used 19 seeks at size 3. Without the hint the optimizer
selected one seek and 33 scanned rows for BETWEEN, and 19 seeks and
nine scanned rows for IN with the same result. Size 2 brought both
forms to one seek and 33 scanned rows. These are access-count
comparisons. The documentation's guidance is compatible with the
observations, and choosing the better access path still depends on
the scan work avoided. [Optimize range key lookups](https://docs.cloud.google.com/spanner/docs/sql-best-practices#optimize-range-lookups) · [Filter tree and correlated scans, §4](https://research.google/pubs/spanner-becoming-a-sql-system/)

The managed database was dropped and returned `NotFound`. Both local
Omni containers terminated.

### Optimizer versions for the discrete-key and pagination examples

On November 28, the same 30 query and parameter combinations ran with
each supported optimizer version (1 through 9) and with the version
omitted. Managed GoogleSQL and Omni `2026.r4-lts.3` both reported
version 9 for the default and the requested version for every
explicit setting. Results and ordering matched across all 600
profiles. Each fixture used a strong read-only snapshot per engine.
[Replay inputs and compact profiles](evidence/managed-recheck-20261127/seek-optimizer-versions.json)

In the nine-group composite-key fixture `(S, K DESC, Id DESC)`,
with the base table forced and no `SEEKABLE_KEY_SIZE`, version 7
changed where the `Id = 1` predicate was evaluated for `BETWEEN`.
These values matched across the two engines.

| K predicate | Optimizer versions | Effective seek key size | Id predicate | Seeks (no LIMIT / LIMIT 9 / LIMIT 10) | Rows scanned |
| --- | --- | ---: | --- | --- | ---: |
| `BETWEEN` | 1–6 | 3 | Seek | 19 / 18 / 19 | 9 |
| `BETWEEN` | 7–9 and default | 2 | Residual | 1 / 1 / 1 | 33 |
| `IN UNNEST(@ks)` listing all nine K values | 1–9 and default | 3 | Seek | 19 / 18 / 19 | 9 |

Explicit size 2 or 3 produced the corresponding access path for either
predicate on every version tested. The single-key sparse fixture also
stayed at 1, 1 and 5 seeks for the range, the contiguous array and the
even-only array respectively. The version boundary for the unhinted
seek key size is consistent with version 7 introducing statistics-based
selection between seek and scan plans for queries with incomplete seek
predicates. The test establishes the boundary on these fixtures. It
does not identify the internal rule responsible.
[Optimizer version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions)

The 100-row cursor page over `(Status, UpdatedAt DESC, Id DESC)` kept
the same access path at every tested version. Omitting the seek key
size or forcing size 3 used 202 seeks with no deletes or with 1,000
deleted entries sharing the cursor timestamp but outside the cursor
predicate. It used 2,202 when the deleted entries were placed within
the page. Size 2 used one seek for all three placements, scanned 101
live rows instead of 100, and scanned all 1,000 deleted entries in
both deletion cases. One PROFILE per combination establishes plan
and access-count differences. Latency rankings require repeated
timing runs.

The dedicated managed database returned `NotFound` after deletion.

### Explicit seek key sizes on managed Spanner and Omni

The November 28 replay executed 8,640 statements per engine in managed
GoogleSQL (Enterprise, Tokyo) and pinned Spanner Omni 2026.r4-lts.3.
It crossed optimizer versions 1 through 9 and omission (effective
version 9), `AUTO_PARAMETER` `AUTO`, `ON` and `OFF`, and equivalent bound and
literal predicates. The sparse, composite and cursor cases tested
omission and every seek key size from -1 through 17. Composite LIMIT 9
and LIMIT 10 controls covered omission and sizes 0 through 4. Both
engines returned the same ordered rows, reported scan metrics and
operator predicates in every successful pair (2,880 per engine).
[Exact SQL and compact profiles](evidence/managed-recheck-20261127/seek-size-managed-matrix.json)

Size 0 changes predicate placement. Size 1 matches the omitted hint in
the sparse case. These observations matched across both engines in all
1,200 size-0/1 pairs. The upper `Distributed Union` retained its
`Split Range` even when the lower `Scan` reported `Full scan`.

| Case | Size | Scan Seek Condition | Filter Scan Residual Condition | Split Range | Seek Count | Rows scanned |
| --- | --- | --- | --- | --- | ---: | ---: |
| Sparse `K BETWEEN` | 0 | Absent, Full scan flag | K range | K range | Absent | 5 |
| Sparse `K BETWEEN` | 1 | K range | Absent | K range | 1 | 5 |
| Composite `BETWEEN`, no `LIMIT` | 0 or 1 | S equality | K range and Id equality | Full predicate | Absent | 33 |
| Cursor page, no deletions | 0 or 1 | Status equality | Timestamp and Id cursor predicate | Full predicate | Absent | 101 |

The Filter Scan metadata still distinguishes size 0 from size 1.
In the composite and cursor cases the lower Scan keeps the leading
equality at either size. In the sparse case the Full scan flag describes
the lower Scan, while Split Range supplies the range predicate to the
Distributed Union. Treat the missing Seek Count as an unreported
statistic. [Scan and Filter Scan](https://docs.cloud.google.com/spanner/docs/query-operators-leaf#scan) · [Split pruning](https://docs.cloud.google.com/spanner/docs/query-operators-distributed#distributed-union)

Both engines accepted explicit sizes from 0 through the available key
width on these queries (1 for Sparse and 3 for Composite and
ByStatusUpdatedAt). Both rejected in-range values above that width as
`InvalidArgument`. Managed returned the generic “Request contains an
invalid argument.” message in 5,040 attempts. Omni returned the same
code with an empty message. Both engines reported an explicit
invalid-hint message for -1 and 17. The documented hint value range is
0 through 16. [Table hints](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#table-hints)

Each accepted explicit size kept its seek and residual placement and
its counters across the optimizer versions and parameterization choices.
Omitting the hint retained the version 6-to-7 boundary for the
compound BETWEEN. Cursor cases with 1,000 deleted keys scanned those
keys at sizes 0, 1 and 2 for either placement. Size 3 scanned none at
the cursor timestamp on the excluded Id side and all 1,000 when
they lay inside the page. This matrix compares plans and access counts.
The managed database returned `NotFound` after deletion.

### Registered string and index queries, NULL keys and equivalent OR

The November 28 follow-up ran 2,635 PROFILE attempts per engine on
managed GoogleSQL (Enterprise, Tokyo) and Omni `2026.r4-lts.3`. It reused
the registered music schema, string-query registry and fixture rows.
Separate stages held SingerId values fixed while changing nullability,
inserted actual NULL keys, and compared array membership to disjunctions.
Both engines produced the same outcomes and scan metrics on these
inputs. Rejected hint messages differ by engine.
[Exact SQL, DDL and compact profiles](evidence/managed-recheck-20261127/registered-seek-null-and-or.json)

On the 138-row SongsBySongName fixture, all three prefix forms return
six rows. The LIKE literal at `AUTO` or `OFF` scans six rows. ON replaces
the pattern with an automatic parameter, leaves LIKE as a residual
condition, and scans 138. Binding the LIKE pattern has the same
138-row count. A bound STARTS_WITH predicate scans six rows in all
three modes. Explicit seek key size 1 reports one seek in both LIKE
shapes, including the full scan with the parameterized pattern.
[Prefix search guidance](https://docs.cloud.google.com/spanner/docs/sql-best-practices)

The largest accepted size on SingersByFirstLastName varied with the
predicate. FirstName and LastName equality accepted up to 1. Using a
LastName range raised the limit to 2. Adding SingerId equality to the two
name equalities raised it to 3. On SongsBySongName, equality on SongName,
SingerId and AlbumId accepted at most 1. Adding TrackId equality
accepted 4. SongName and TrackId equality also accepted 4 with the
intermediate keys unconstrained. For the same Albums table, a scan
without WHERE accepted size 16 and omitted `Filter Scan`. A foldable
`WHERE TRUE` behaved the same under AUTO and OFF. Binding TRUE, or
parameterizing it with ON, rejected size 3. These cases qualify the
key-width boundary observed in the earlier range matrix.

For the nullability control, SingerId remained the primary key in
four tables with identical data. SingerId's and the names' NOT NULL
annotations crossed independently, with both name columns changed
together. The same predicate shape accepted the same sizes across
all four schemas. A separate write then inserted a NULL SingerId in
each nullable table. The two NOT NULL inserts returned
`FailedPrecondition`. The names-only query gained the NULL row on
each nullable table and kept its maximum size of 1. All four
original predicate shapes kept their accepted sizes. `IS NULL` and
`IS NOT DISTINCT FROM` a bound NULL found the stored NULL row.
Ordinary equality to a bound NULL returned zero rows.

For the INT64 controls, equalities on the same K joined by OR
formed an IN expression in the observed seek predicate. Literal
and bound OR, IN lists and IN UNNEST had the same counters for the
same values and hint settings. Distributing a shared Id equality
inside each OR arm produced the same behavior in the composite
case. The table shows version 9 and AUTO.

| Fixture and equal-value set | Explicit size | Seek Count | Rows scanned |
| --- | ---: | ---: | ---: |
| Sparse K, nine contiguous integers | 1 | 1 | 5 |
| Sparse K, five separated integers | 1 | 5 | 5 |
| Composite K, nine contiguous integers and Id equality | 2 | 1 | 33 |
| Composite K, nine contiguous integers and Id equality | 3 | 19 | 9 |
| Composite K, five separated integers and Id equality | 2 | 5 | 17 |
| Composite K, five separated integers and Id equality | 3 | 5 | 5 |

With size 2, Id is residual and the count follows the K intervals.
With size 3, neighboring K values and a fixed Id can require traversal
within a composite range. LIMIT 9 stops at 18 seeks in the contiguous
case with size 3. At versions 7 and 9 with the size omitted, the composite BETWEEN uses
one seek and 33 scanned rows. Its equivalent contiguous IN and OR forms
use 19 seeks and nine scanned rows.

NULL provides an example of semantic equivalence with different access
paths. With an actual NULL SingerId, `IN UNNEST([NULL, 5])` and the
disjunction with equality to NULL both returned only 5. At size 3, the
array form reported one seek and the disjunction reduced to a point
predicate with no Seek Count field. Adding an `IS NULL` arm instead
selected the NULL row as well and reported two seeks at size 3.
[GoogleSQL IN and NULL semantics](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/operators)

The test compared plans and logical scan counts. The managed database
returned `NotFound` after deletion.

### Bounds on all index keys and on non-leading keys

The managed GoogleSQL replay and Omni 2026.r4-lts.3 used the same
executable, registered 40-row Singers fixture and forced
`SingersByFirstLastName` index. The index declares FirstName and LastName.
The plans also use SingerId as the third key. The 12 cases crossed optimizer versions
1 through 9, `AUTO_PARAMETER` `AUTO`, `ON` and `OFF`, and omission or
explicit sizes 0 through 4. Per engine, 1,566 of 1,944 PROFILE
attempts succeeded and 378 returned `InvalidArgument`. Successful plans,
predicate placement, result multisets and scan counters matched.
[Exact SQL and compact profiles](evidence/managed-recheck-20261127/seek-all-ranges-managed-and-omni.json)

For ranges on all three keys, sizes 0 through 3 were accepted and
size 4 was rejected. The table uses the bounds FirstName >= 'A' and
< 'C', LastName >= 'M' and < 'T', and SingerId from 2 through 5.
The literal and bound forms and the inclusive BETWEEN control
had the same rows and counters on this data.

| Size | Scan Seek Condition columns | Seek Count | Rows scanned |
| --- | --- | ---: | ---: |
| 0 | None, `Full scan` flag | Absent | 5 |
| 1 | FirstName | 1 | 5 |
| 2 | FirstName, LastName | 5 | 4 |
| 3 | FirstName, LastName, SingerId | 11 | 3 |

Every accepted size returned the same three rows. The predicates beyond the
chosen key size were residual. The enclosing `Distributed Union`
retained the full `Split Range` at size 0. With size omitted, versions
1 through 6 chose size 3 and versions 7 through 9 chose size 1.

Without a predicate on FirstName, the unhinted plans retained a
`Split Range` and reported a full scan of all 40 rows. Explicit sizes moved
lower-key ranges into `Seek Condition` as shown below. This also worked
with a missing middle key. The LastName-only case accepted size 2 and
rejected size 3.

| Range predicates present | Explicit size | Seek Count at that size | Rows scanned, omitted / explicit |
| --- | ---: | ---: | ---: |
| LastName only | 2 | 7 | 40 / 4 |
| SingerId only | 3 | 17 | 40 / 4 |
| LastName and SingerId | 3 | 13 | 40 / 3 |
| FirstName and SingerId | 3 | 13 | 5 / 4 |

For a SingerId-only range, forcing size 2 reported seven seeks while
keeping SingerId residual and scanning 40 rows. With FirstName in
the predicate and LastName skipped, size 2 also left SingerId residual.
These cases distinguish the requested prefix of the index from the
number of constrained columns and from the number of predicates in
Seek Condition. The counters establish the seek and scan tradeoff on
this data. The managed database returned `NotFound` after deletion.

## Other verified behavior

- **UUID keys.** All four GoogleSQL targets created a UUID primary key with a `NEW_UUID()` default, a UUID foreign key, and a regular secondary index. The generated UUID had 36 characters in canonical text and version digit 4. A forced index read found the child row, and a write with a missing parent failed with `FailedPrecondition`. [Type reference](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-types#uuid_type)
- **Queues.** All four engines in both dialects committed a guarded delete of step 1 and an insert of step 2 in one read-write transaction. Both statements affected one row. On retry the zero-row delete raised `OutOfRange` and step 2 remained the only message. This exercises the guide's per-entity chaining example. Concurrent worker scheduling and the guide's longer claim-recovery protocol were outside the fixture. [Ordered processing guide](https://docs.cloud.google.com/spanner/docs/queues/queues-in-order)
- **Index alteration and timestamps.** All four GoogleSQL targets accepted plain `ALTER INDEX ... ADD/DROP STORED COLUMN` and rejected column-level `IF [NOT] EXISTS`. With no explicit `default_time_zone` row, winter and summer timestamp strings passed the Pacific offset controls (UTC−8 and UTC−7) and the explicit UTC controls. [Fixture SQL](evidence/managed-recheck-20261127/fixtures.json)

## Upstream and routine verification

The mirror advanced from `53b1cf9` through `2ac2413` to `46b8963`. All 24 changed documentation bodies matched Developer Knowledge after removing mirror frontmatter and trimming surrounding whitespace. The managed release page gained 31 date headings, including library backfills, and changed 13 existing sections. The newest entry was November 23 for the Python 3.72.1 and Go v1.96.2 metrics-exporter fixes. BigQuery showed the same date and only the product `Spanner` under the Spanner name filter. The managed Atom feed remained byte-identical to November 25 and still led with the November 18 QueryData preview. The two commits also revised the Studio tutorial and direct-connectivity networking guidance. [Mirror diff](https://github.com/apstndb/spanner-docs-mirror/compare/53b1cf924b4243d286afaeb9ae6d0a76b3d12fd2...46b8963129284d8e41bd6f08beccc3ea56e43dad) · [Managed release notes](https://docs.cloud.google.com/spanner/docs/release-notes) · [Atom](https://docs.cloud.google.com/feeds/spanner-release-notes.xml)

The latest Omni and Emulator tags and their Linux amd64 and arm64 manifests matched November 25. The latest GoogleSQL frontend release remained 2026.11.3. The Omni release page now led with a November 20 breaking-change notice. TLS-enabled LTS.3 installations require TLS for remote trace export, including loopback TCP collectors. The chart registry served Helm 2.0.0 with top-level `appVersion: 2026.r4-lts.3` and Jaeger TLS-secret validation. The release note also requires an initial admin-password secret for new encrypted installations. Kubernetes installation, trace traffic and network routing were not exercised. [Omni release notes](https://docs.cloud.google.com/spanner-omni/release-notes) · [GoogleSQL release](https://github.com/google/googlesql/releases/tag/2026.11.3) · [Registry digests](evidence/managed-recheck-20261127/receipt.json)

On the existing read-only GoogleSQL database, all 272 routine queries retained their November 25 status and result fields. Twenty-four row multisets differed in live statistics and server time. All 72 GoogleSQL release probes matched in status, fields, decoded rows and normalized diagnostics. The 48 tables / 310 columns in `INFORMATION_SCHEMA` and 52 / 630 in `SPANNER_SYS` had identical surface hashes. The drift gate again reported the six known `TXN_STATS_TOP_*` columns beyond the 624-column repository baseline. The empty-schema canonical DDL test passed. On the populated fixture it identified the array-partitioned search DDL as an unexpected parse failure. [Routine baseline and replay](managed-omni-emulator-catalogs-20261125.md) · [Release probe inputs](evidence/managed-recheck-20261125/googlesql-release-probes.json)

## Reproduction

The fixture file groups steps by dialect and batch in execution order. Apply each DDL on an empty scratch database, execute each `statements` array in a single read-write transaction, and retain errors for the negative controls. Before the `proto/` steps, supply the [descriptor set](../../../testdata/protos/order_descriptors.pb) with the `CREATE PROTO BUNDLE` in the receipt. For the index comparison, run the read-only helper on `AlbumsByTrack` and `AlbumsPlain` after creating both. To repeat quota probes, set `TEST_REAL_SPANNER_DATABASE` to a managed database of the selected dialect, then run the helper with `google` or `pg`. Build either retained Go source as a `.go` file from the `survey` module with `GOWORK=off GOFLAGS=-mod=readonly`. [Fixture SQL](evidence/managed-recheck-20261127/fixtures.json) · [Index comparator](evidence/managed-recheck-20261127/search-index-ddl.go.txt) · [Quota producer](evidence/managed-recheck-20261127/quota.go.txt)

For a local replay, extract the fixture and controls and feed the two output files to the existing local runner with a pinned Linux arm64 image. The measured runs used these inputs in two passes, repeating prerequisite setup in fresh databases for the additional controls. The managed run recorded 94 fixture steps. Two PostgreSQL steps initially skipped after a non-hidden token column was rejected. Both SQL shapes ran in the corrected hidden-column fixture. The 38 distinct quota cases spanned both dialects, and the proto descriptor was installed separately. Each managed fixture returned `NotFound` after deletion. The local runner confirmed database removal and container cleanup for all six runs. [Local runner and invocation](managed-omni-emulator-catalogs-20261125.md#reproduction) · [Case outcomes](evidence/managed-recheck-20261127/fixture-results.json)

```sh
for dialect in google pg; do
  jq --arg d "$dialect" \
    '{dialect:$d,steps:(.[$d][$d+"-fixture"] + .[$d][$d+"-extra-controls"])}' \
    fixtures.json > "$dialect.json"
done
```
