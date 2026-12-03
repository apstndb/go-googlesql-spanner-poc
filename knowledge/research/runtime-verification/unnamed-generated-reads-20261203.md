---
type: Research Note
title: Unnamed result fields in generated Spanner readers
description: Compare generated Go reads and positional controls for unnamed scalar, nested and set-operation fields on managed Spanner, Emulator and Omni.
tags: [spanner-query-gen, runtime-verification, result-decoding]
status: draft
sources:
  - id: queries
    title: Six self-contained queries and generator configuration
    resource: evidence/unnamed-generated-reads-20261203/queries.yaml
  - id: observations
    title: Runtime identities, Go client version and decoder outcomes
    resource: evidence/unnamed-generated-reads-20261203/observations.json
  - id: nested-result-shapes
    title: Nested STRUCT result shapes and generated reader controls
    resource: evidence/unnamed-generated-reads-20261203/nested-result-shapes.json
---

# Unnamed result fields in generated Spanner readers

On December 3, 2026, read-only probes from base `8a79b52` exercised the existing generated Spanner `many` readers with `cloud.google.com/go/spanner` v1.96.2 on managed Spanner GoogleSQL, Cloud Spanner Emulator 1.5.59 and Spanner Omni 2026.r4-lts.3. The local engines used the repository’s pinned `linux/arm64` images. The new probes reused the six generated `SELECT` bodies, prepending `WITH T AS (SELECT 1 AS Id,'a' AS S), C AS (SELECT 1 AS Id,5 AS CId,'v' AS V)` only ahead of table reads.

The Go client reported `InvalidArgument: unnamed field 0` for top-level `Id + 1`, nested `c.CId + 1` in `ARRAY(SELECT AS STRUCT ...)`, and an unaliased first `SELECT` of `UNION ALL`. The three aliased controls returned 1, 1, and 2 rows. Raw top-level positional reads returned `2` and `"a"`, whereas positional `row.Columns` into `[]*generated.Kids` still failed on the nested unnamed field. Its aliased control decoded `Next=6`. On managed Spanner, top-level `$`-prefixed aliases lose their names, while an explicitly declared `CAST` `STRUCT` field named `$custom` survives.

Generating recursive positional decoders would tie decoding to per-query column order and complicate shared DTO merging and nested null semantics. Instead, `vet` and `generate` require decodable names for Spanner `many`, `one`, and `maybe_one` readers. Implicit column names and declared nested `$custom` fields remain allowed. A separate Omni run accepted all six queries in `plan-report`. BigQuery, federation, and iterator-only DML are excluded.

## Reproduction

Copy the [six-query configuration](evidence/unnamed-generated-reads-20261203/queries.yaml) into a scratch directory and run the generator built from `8a79b52` with `generate --config <path-to-queries.yaml>`. With a GoogleSQL client, call each generated reader as in `probegen.NestedAnonAll(ctx, client.Single())`. Each query supplies its own rows. The [observations](evidence/unnamed-generated-reads-20261203/observations.json) include the generated file digest and the two positional controls for the nested result.

## Nested STRUCT result shapes

A December 3, 2026 follow-up tested 18 queries covering array subqueries and their controls across managed Spanner GoogleSQL, Spanner Omni 2026.r4-lts.3, and
Cloud Spanner Emulator 1.5.59. See
[nested-result-shapes.json](evidence/unnamed-generated-reads-20261203/nested-result-shapes.json).
Managed Spanner and Omni agreed on all 18 cases. They rejected all 10 queries
returning a bare `STRUCT` field inside an `ARRAY<STRUCT>` element (including
across two and three array levels, nullable or quoted child fields, unnamed
parents or children, non-first output columns, and zero-row results) with
`Unimplemented: A struct value cannot be returned as a column value`. Both
accepted all 8 remaining cases, including two- and three-level nested
`ARRAY<STRUCT>` fields built with `ARRAY(SELECT AS STRUCT ...)` and flattened
subquery projections. Emulator 1.5.59 accepted all 18 queries. On all three engines, the generated Go reader decoded `xs[0].children[0].leaves[0].id = 1` in the three-level array control.

Additional managed controls confirm that this check tracks the result type
rather than expression syntax or nullability. An empty typed array of an
invalid nested `STRUCT` type (`ARRAY<STRUCT<child STRUCT<id INT64>>>[]`) still
fails with the same struct-column error, whereas the corresponding nested
`ARRAY<STRUCT>` empty array succeeds. Conversely, structurally valid
`ARRAY<STRUCT>` types still fail on managed Spanner when produced via
struct-literal array constructors (`[STRUCT(...)]`) or nullable expressions
such as `CAST(NULL AS ARRAY<STRUCT<...>>)`. Those expression-level constructor
and nullability errors are distinct and remain outside
`unsupported-spanner-result-shape`.
