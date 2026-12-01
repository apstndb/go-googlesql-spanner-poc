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

On November 13, post-commit consistency queries found one child row without a
matching parent in each of four affected Emulator fixtures and zero in each of
four paired controls. These committed-row checks extend the
[catalog naming comparison](fk-full-name-analysis-20261113.md), which recorded
DDL outcomes and index metadata on each engine.

| GoogleSQL runtime | Historical coverage | Observed result |
| --- | --- | --- |
| Emulator `1.5.59`, `linux/arm64` | Four fixture pairs and one ordinary-index fixture (`324` steps total) | `268` `OK` and `56` `FailedPrecondition` step responses; four of the eight fixtures left one orphan row after commit and four paired controls left zero. |
| Managed Spanner | Six ordinary-index phases (`96` planned steps) | `66` successful steps, `6` `FailedPrecondition` refusals when adding the FK (leaving the existing index unchanged), and `24` dependent steps skipped. |
| Omni `2026.r4-lts.2`, `linux/arm64` | Same six ordinary-index phases (`96` planned steps) | Same `66` successful, `6` `FailedPrecondition`, and `24` skipped steps, with identical DDL and index observations. |

The post-commit row counts measure enforcement on Emulator. On managed and
Omni, the 24 skipped steps followed rejected DDL and supply no DML evidence.
The [receipt](evidence/fk-enforcement-20261113/summary.json) records the
container image digests and confirms cleanup on all three engines. Managed
Spanner did not expose a build ID. The archived totals use the final runs
after corrections to column qualification, fixture initialization and teardown.

## Checking a fixture

Use a fresh GoogleSQL schema per fixture and record the FK definition and index
metadata before and after DDL. If the FK is created, check committed rows in a
new transaction after each write. For an enforced single-column baseline from
`Child.ParentId` to `Parent.Id`, seed a parent and matching child and expect
zero orphans; in a separate transaction, inserting a child referencing an absent
parent should fail and leave the count unchanged. Fully qualify both sides of
the consistency query:

```sql
SELECT COUNT(*) AS orphan_count
FROM Child AS c
LEFT JOIN Parent AS p ON p.Id = c.ParentId
WHERE c.ParentId IS NOT NULL AND p.Id IS NULL;
```

This single-column query illustrates the consistency-check procedure rather than
the four affected historical fixtures. The separate
[November 16 three-column comparison](evidence/fk-validation-20261116/summary.json)
retains its own input fingerprints, four runtime results, and indexed control.
