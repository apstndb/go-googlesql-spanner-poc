---
type: Research Note
title: Omni query plans across optimizer versions and explicit statistics packages
description: A 59-case matrix measures which PLAN shapes and scan counts change when an ANALYZE-generated package is selected at optimizer versions 1 through 9.
tags: [spanner-omni, optimizer, statistics, profile, query-plan]
status: draft
sources:
  - id: matrix
    resource: evidence/omni-optimizer-statistics-matrix-20261212/matrix.csv
    title: PLAN and PROFILE observations for all 531 case-version cells
  - id: plan-excerpts
    resource: evidence/omni-optimizer-statistics-matrix-20261212/plan-excerpts.json
    title: Operators, scan targets, and batch bindings at selected version boundaries
  - id: receipt
    resource: evidence/omni-optimizer-statistics-matrix-20261212/receipt.json
    title: Runtime identity, package selection, and capture receipts
  - id: version-history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-history
    title: Spanner query optimizer version history
---

# Omni query plans across optimizer versions and explicit statistics packages

On December 12, 2026 JST, Spanner Omni `2026.r4-lts.3` (`linux/arm64`) executed a 59-case matrix across optimizer versions 1 through 9. The matrix covered 45 replay and derived cases plus 14 competing-index controls across two disposable databases. Each case ran twice in `PLAN` and `PROFILE` with the statistics-package option unset before `ANALYZE`, then twice with the generated package explicitly selected. Across all **531 case-version cells**, repeats were stable and result multisets matched between the two phases. [Full matrix](evidence/omni-optimizer-statistics-matrix-20261212/matrix.csv) · [Runtime and per-cohort package receipts](evidence/omni-optimizer-statistics-matrix-20261212/receipt.json)

| Optimizer | PLAN changes | Scan-count changes |
| --- | ---: | ---: |
| v1–v3, per version | 6 | 6 |
| v4 | 18 | 17 |
| v5 | 21 | 13 |
| v6 | 17 | 11 |
| v7 | 18 | 12 |
| v8–v9, per version | 17 | 12 |

`PLAN` comparisons normalize the returned plan tree with execution statistics excluded, and scan counts report query-level `PROFILE` `rows_scanned`. Every `PROFILE` confirmed the requested optimizer version. The `PROFILE` statistics-package field was empty in the unpinned baseline and returned the exact `analyze_*` package name in every pinned capture. In both cohorts, the initial package catalog was empty. The catalog after `ANALYZE` also showed an `auto_*` package with a name timestamp at or before the first baseline `PROFILE` request. The measurements leave open when those packages became usable and whether the optimizer used them in the baseline. [Package catalogs and timestamps](evidence/omni-optimizer-statistics-matrix-20261212/receipt.json)

## Version boundaries and release history

Within each optimizer version, the table below compares the unpinned pre-`ANALYZE` captures with the later captures pinned to the generated package. The release history provides possible explanations for the observed plan shifts.

| Case | Scan-count changes | Related history |
| --- | --- | --- |
| `Songs` descending `LIMIT 1` returning `Duration` | v1–v4 stayed at 1,000. v5–v9 changed from 2 to 1,000. | The v5 index and sort cost model is consistent with the switch from a descending index plus back join to a table scan and `Sort Limit`. The v3 LIMIT entry concerns sort placement within an Apply plan. [v5](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5) · [v3](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-3) |
| Two-way join of 12,000 and 10 rows | v5–v9 changed from 12,120 to 130. | The v5 cost-based join input reordering fits the reversal. `Distributed Cross Apply` stayed in the plan, with the 10-row table driving the lookups after ANALYZE. [v5](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5) |
| `FULL JOIN` | v7–v9 changed from 20 to 10. | This boundary fits the v7 cost-based hash join selection. The plan moves from a union of distributed outer and anti-semi apply to a single `Hash Join (BUILD_PROBE_OUTER)`. [v7](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-7) |
| Three-way join of 12,000, 1,000 and 10 rows | v5–v7 changed from 24,120 to 13,120. v8–v9 changed from 24,120 to 140. | The v8 join reordering improvements fit the change from driving with the 1,000-row table to driving with the 10-row table. Both analyzed plans use `Distributed Cross Apply`. [v8](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-8) |
| FK backing-index point lookup | v4 changed from 1,000 to 2. v5 changed from 2 to 1,000. v6–v9 stayed at 2. | The v4 secondary-index selection, v5 index cost, and v6 cardinality and cost changes are plausible contributors. The history and PLAN lack the estimates needed to attribute the reversal to an individual rule. [v4](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-4) · [v5](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5) · [v6](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-6) |

In v1–v3, the observed changes between phases were confined to six equality cases in the competing-index fixture. Those queries used a table scan in the baseline and the index on `A` with the generated package, consistent with v1 statistics-based index selection. In the mirrored distribution where `B` was more selective, that choice scanned 9,010 rows, whereas forcing the `B` index read 20 rows and returned the same row multiset. [v1 history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-1)

From v8 to v9, six queries changed `PLAN` shape in both phases while scan counts stayed the same. For queries against the five `Samples*` tables, `Create Batch` changed from `Id, Seq` to `Id, __row_id` and the output restored `Seq`. The retained excerpt shows the `Samples` case. In the small inner join, `K` remained in the batch as the lookup key and the output restored `Id`, matching the v9 release note on sending fewer input columns to the map side of distributed apply. [v9 history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-9) · [Selected PLAN excerpts](evidence/omni-optimizer-statistics-matrix-20261212/plan-excerpts.json)

## Reproduce

Run from the `spanalyzer` repository root at commit `9ce2d8922b16089e6df890710637be0e5752c2c5`. The [Go probe](evidence/omni-optimizer-statistics-matrix-20261212/probe.go.txt) starts the pinned Omni image and creates one disposable database per cohort from the supplied schemas, seeds, SQL, and typed bindings. Each cohort generates one statistics package after seeding and sets `ALTER STATISTICS … SET OPTIONS (allow_gc=false)` before requesting it in `PLAN` and `PROFILE`. The original cohorts ran concurrently in separate containers, and both completed cleanup. The commands below replay them sequentially.

```sh
(
  set -e
  evidence=/absolute/path/to/retained/omni-optimizer-statistics-matrix-20261212
  scratch=$(mktemp -d)
  unset SPANNER_EMULATOR_HOST SPANNER_OPTIMIZER_VERSION
  jq -n --arg target "$PWD/cmd/spanner-query-gen/omni_analyze_version_matrix_probe_test.go" \
    --arg src "$evidence/probe.go.txt" '{Replace:{($target):$src}}' > "$scratch/overlay.json"
  for cohort in existing competing-indexes; do
    mkdir "$scratch/$cohort"
    cp "$evidence/$cohort/fixture.json" "$scratch/$cohort/"
    OMNI_ANALYZE_ARTIFACTS="$scratch/$cohort" CGO_ENABLED=0 \
      go test -overlay "$scratch/overlay.json" ./cmd/spanner-query-gen \
      -run '^TestOmniAnalyzeVersionMatrix$' -count=1 -timeout=40m
  done
  git rev-parse HEAD > "$scratch/source-head.txt"
  cp "$evidence/summarize.py" "$scratch/"
  python3 "$scratch/summarize.py"
)
```
