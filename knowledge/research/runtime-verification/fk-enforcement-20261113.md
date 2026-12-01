---
type: Research Note
title: "Foreign-key enforcement controls, 2026-11-13"
description: "Committed-row checks on Emulator and ordinary-index DDL controls on managed Spanner and Omni."
tags: [foreign-keys, emulator, spanner-omni, managed-spanner]
status: draft
sources:
  - id: observations
    resource: evidence/fk-enforcement-20261113/summary.json
    title: "Corrected November 13 run counts, consistency checks and runtime identities"
---

# Foreign-key enforcement controls

On November 13, a post-commit query found one child without a matching
parent in each of four affected Emulator fixtures and zero in each of four
paired controls. These data checks extend the [catalog naming comparison](fk-full-name-analysis-20261113.md),
which established what DDL and index rows each engine exposed.

| GoogleSQL runtime | Coverage | Observed result |
| --- | --- | --- |
| Emulator 1.5.59, linux/arm64 | Eight paired fixtures and one ordinary-index fixture, 324 steps total | 268 OK and 56 FailedPrecondition. The four positive orphan counts came from the eight paired fixtures. |
| Managed Spanner | Six ordinary-index phases, 96 planned steps | All six attempts to add the FK returned FailedPrecondition. The existing index was unchanged in every phase. |
| Omni 2026.r4-lts.2, linux/arm64 | Same six phases | Same DDL and index observations as managed Spanner. |

Each managed and Omni run recorded 66 successful steps, six DDL refusals
and 24 dependent steps skipped after the refusals. Those skips provide no
write-enforcement result. The [receipt](evidence/fk-enforcement-20261113/summary.json)
identifies the local manifests and records cleanup for all three runs.
The managed service did not expose a build ID.

## Checking a fixture

Use a fresh GoogleSQL schema per fixture. Record the FK definition and the
index metadata before and after the DDL. If the FK was created, check the
stored rows in a new transaction after each commit. For a baseline with
an enforced single-column FK from `Child.ParentId` to `Parent.Id`, seed a
parent and matching child and expect zero orphans. In a separate transaction,
a child insert referencing an absent parent should fail and leave the
count unchanged. Fully qualify both sides of the consistency check:

```sql
SELECT COUNT(*) AS orphan_count
FROM Child AS c
LEFT JOIN Parent AS p ON p.Id = c.ParentId
WHERE c.ParentId IS NOT NULL AND p.Id IS NULL;
```

This baseline illustrates the consistency check. The table above uses only
the final historical runs, after correcting column qualification, fixture
initialization and teardown. The separate [November 16 three-column comparison](evidence/fk-validation-20261116/summary.json)
retains its own inputs' fingerprints, four runtime results and indexed control.
