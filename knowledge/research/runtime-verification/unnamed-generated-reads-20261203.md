---
type: Research Note
title: Unnamed result fields in generated Spanner readers
description: Compare generated Go reads and positional controls for unnamed scalar, nested and set-operation fields on managed Spanner and Emulator.
tags: [spanner-query-gen, runtime-verification, result-decoding]
status: draft
sources:
  - id: queries
    title: Six self-contained queries and generator configuration
    resource: evidence/unnamed-generated-reads-20261203/queries.yaml
  - id: observations
    title: Runtime identities, Go client version and decoder outcomes
    resource: evidence/unnamed-generated-reads-20261203/observations.json
---

# Unnamed result fields in generated Spanner readers

On December 3, 2026, read-only probes from base `8a79b52` exercised the existing generated Spanner `many` readers with `cloud.google.com/go/spanner` v1.96.2 on managed Spanner GoogleSQL and Cloud Spanner Emulator 1.5.59 (`linux/arm64`, repository pin), matching earlier local Spanner Omni `r4-LTS.3` results for the three `*All` failures and aliased controls. The new probes reused the six generated `SELECT` bodies, prepending `WITH T AS (SELECT 1 AS Id,'a' AS S), C AS (SELECT 1 AS Id,5 AS CId,'v' AS V)` only ahead of table reads.

The Go client reported `InvalidArgument: unnamed field 0` for top-level `Id + 1`, nested `c.CId + 1` in `ARRAY(SELECT AS STRUCT ...)`, and an unaliased first `SELECT` of `UNION ALL`. The three aliased controls returned 1, 1, and 2 rows. Raw top-level positional reads returned `2` and `"a"`, whereas positional `row.Columns` into `[]*generated.Kids` still failed on the nested unnamed field. Its aliased control decoded `Next=6`. On managed Spanner, top-level `$`-prefixed aliases lose their names, while an explicitly declared `CAST` `STRUCT` field named `$custom` survives.

Generating recursive positional decoders would tie decoding to per-query column order and complicate shared DTO merging and nested null semantics. Instead, `vet` and `generate` require decodable names for Spanner `many`, `one`, and `maybe_one` readers. Implicit column names and declared nested `$custom` fields remain allowed. A separate Omni run accepted all six queries in `plan-report`. BigQuery, federation, and iterator-only DML are excluded.

## Reproduction

Copy the [six-query configuration](evidence/unnamed-generated-reads-20261203/queries.yaml) into a scratch directory and run the generator built from `8a79b52` with `generate --config <path-to-queries.yaml>`. With a GoogleSQL client, call each generated reader as in `probegen.NestedAnonAll(ctx, client.Single())`. Each query supplies its own rows. The [observations](evidence/unnamed-generated-reads-20261203/observations.json) include the generated file digest and the two positional controls for the nested result.
