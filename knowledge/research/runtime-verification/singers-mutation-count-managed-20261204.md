---
type: Research Note
title: Singers mutation estimates and managed Spanner CommitStats
description: Four managed GoogleSQL commits verify the mutation-count bounds and old-row estimates in the Singers skill example.
tags: [managed-spanner, mutation-count, runtime-verification]
status: draft
sources:
  - id: observations
    resource: evidence/singers-mutation-count-managed-20261204/observations.json
    title: Exact fixture, estimates, row reads and captured CommitStats
---

# Singers mutation estimates and managed Spanner CommitStats

On December 4, 2026 JST, four single-row Mutation API updates on managed
Spanner GoogleSQL in `regional-asia-northeast1` matched the
[skill example](../../../README.md#agent-skill-experimental) estimates from
spanalyzer at `ca4d303`. The [capture](evidence/singers-mutation-count-managed-20261204/observations.json)
records the effective bounds, before and after rows, commit timestamps and
`CommitStats.mutation_count`.
The instance configuration came from a Spanner instance describe before the run.

| Old row supplied to spanalyzer | Row before commit | Effective estimate | Managed mutation count |
| --- | --- | ---: | ---: |
| None | `(Ada, Reed)` | 2–4 | 2 |
| None | `(Ada, Park)` | 2–4 | 4 |
| `(Ada, Reed)` | `(Ada, Reed)` | 2 | 2 |
| `(Ada, Park)` | `(Ada, Park)` | 4 | 4 |

Without old-row facts, the two observed counts reached both ends of the
range. The schema-only bounds stayed at 2–4 in all three estimate cases.
Supplying the old row narrowed the effective estimate. When the surname
changed, replacing the secondary index entry added two mutation units.

## Reproduction

1. In a dedicated GoogleSQL database, apply the capture's `ddl`, which creates
   `Singers` and an ordinary secondary index on `(FirstName, LastName)`.
2. Save `ddl` as `schema.sql` and `mutations` as `update.json`. Run
   `go run ./cmd/spanner-analyzer --mode mutation_count --ddl schema.sql --mutations-file update.json --output json`
   from the spanalyzer checkout at the recorded revision, adjusting the
   input paths as needed. Repeat with `--mutation-facts-file` set to the JSON
   array under `old_row_facts.same` or `old_row_facts.changed`.
3. Before each measured commit, use a separate write to prepare
   `SingerId=1` with `FirstName='Ada'` and the starting surname shown in the
   table, then read the row back.
   Send the capture's single `update` mutation in a REST `Commit` request
   with `singleUseTransaction: {"readWrite": {}}` and `returnCommitStats: true`.
   Check that the response includes `commitStats.mutationCount` and that the
   row reads back as `(Ada, Reed)`.

The dedicated database was deleted and a subsequent describe returned
`NOT_FOUND`.
