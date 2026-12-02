---
type: Research Note
title: GoogleSQL 2026.12.1 feature probes
description: A probe matrix for the December GoogleSQL export, with controls for aggregate ordering, nullable graph elements, arrays, table versioning and upsert syntax on Spanner Omni.
tags: [googlesql, spanner-omni, runtime-verification, gql, aggregate-functions]
status: draft
sources:
  - id: upstream
    title: December export compared with the November 25 baseline
    resource: https://github.com/google/googlesql/compare/762ca7a16f2b555c85b6f9250c713a82bd1052d6...7a2dc7f58effd544ad61527605dbbe96685835e4
  - id: cases
    title: Ordered SQL inputs and fixture dependencies
    resource: evidence/googlesql-20261202/cases.json
  - id: results
    title: Omni r6 outcomes and image identity
    resource: evidence/googlesql-20261202/omni-r6.json
  - id: lts
    title: Omni LTS.3 image identity and differences from r6
    resource: evidence/googlesql-20261202/omni-lts-comparison.json
---

# GoogleSQL 2026.12.1 feature probes

One upstream commit separates the [November 25 baseline](googlesql-release-deltas-20261125.md) at `762ca7a` (2026.11.3) from `7a2dc7f` (2026.12.1). Git reports 272 changed paths with rename detection enabled. The export mixes reference implementations, compliance tests, parser gates and documentation edits. The table identifies the upstream evidence for each candidate, and the runtime observations below record which cases reached execution on Omni. [Upstream comparison](https://github.com/google/googlesql/compare/762ca7a16f2b555c85b6f9250c713a82bd1052d6...7a2dc7f58effd544ad61527605dbbe96685835e4)

## What the probes distinguish

| Upstream change | What to look for on Spanner |
| --- | --- |
| The aggregate ORDER BY rewriter has a regression case for `STRING_AGG` where the delimiter matches an ordering expression. | `aggregate.delimiter-order` should return `a`. The controls independently remove the constant sort key, substitute a different constant, and use the upstream DISTINCT example. [Reference cases](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/compliance/testdata/aggregation_order_by_queries.test) |
| Cross-type graph element casts preserve SQL NULL in the new distinctness tests. `ELEMENT_DEFINITION_NAME_IS` gained documentation and already appeared in earlier analyzer tests. | Check the NULL inputs before comparing them, both in top-level GQL and via `GRAPH_TABLE`. Test a valid identifier, an unknown identifier, a quoted string and a NULL element separately. [Distinctness cases](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/compliance/testdata/graph_table_gql_extended2.test) · [Graph predicate](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/docs/graph-operators.md#element_definition_name_is_predicate) |
| `ARRAY_REDUCE` gained compliance coverage after its earlier introduction. `ARRAY_SORT` gained an experimental flag and ordering enums. The diff adds no callable SQL signature for it. The aggregate docs removed the array exclusion for `MIN` and `MAX`. | Exercise the reducer's initial value, index, finisher, NULLs, empty input and SAFE form. Test `ARRAY_SORT` as a discovery call. Probe `MIN` and `MAX` separately on two array-valued rows. The batch also places the array functions on a primary key and its bound. [Reduce cases](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/compliance/testdata/array_reduce.test) · [Feature flags](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/public/options.proto) |
| Per-column `INSERT OR UPDATE ... USING FUNCTION` gained resolver coverage. Table versioning, top-level string-literal table references and aggregate context shifts changed in the grammar. The upstream resolver still rejects the tested aggregate `AT` form even with its parser gate enabled. | Use one existing and one absent key, observe values inside a transaction and roll back. Test table `AT (version => ...)` independently of aggregate `AT (...)`, and distinguish ordinary table references from `TABLE '...'`. [Upsert cases](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/analyzer/testdata/dml_insert.test) · [Measure diagnostics](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/analyzer/testdata/measures_errors.test) |
| The reference implementation adds evaluators for `VARIANT_QUERY`, `VARIANT_QUERY_STRING` and `VARIANT_TYPE`. Other changes cover HOP minimum timestamps, ALIGN first/last metrics, group rows, column-list defaults in TVFs and lambda UDA inlining. | Separate function lookup or prerequisite DDL rejection from value semantics. Keep calls to rejected TVF/UDA definitions as blocked cases. [VARIANT evaluator](https://github.com/google/googlesql/blob/7a2dc7f58effd544ad61527605dbbe96685835e4/googlesql/reference_impl/functions/variant.cc) |

Repeated-proto UNNEST examples are documentation changes. Nested graph DML targets, proto descriptors, catalog annotation propagation and internal evaluator configuration are outside this fixture. Managed Spanner was not run for the 2026.12.1 candidate batch.

## Omni observations

Omni 2026.r6 and 2026.r4-lts.3 on linux/arm64 returned the same values and status codes across all 74 steps. The batch includes setup and controls. Each run recorded 27 successes, 40 `InvalidArgument`, four `Unimplemented` and one `Internal`. Two dependent calls were skipped after their definitions failed. Only the wording of the `unpack.alias` diagnostic differed. The [LTS comparison](evidence/googlesql-20261202/omni-lts-comparison.json) records that difference against the r6 receipt.

On both images, the delimiter-matching `STRING_AGG` case returned gRPC `Internal` with an empty description. Both single-change controls returned `a`, as did the separate DISTINCT example. The upstream compliance case expects `a` for the original query too.

The graph fixture returned a present `ProbeItems` node and two NULL optional bindings of different element types. In both query forms, `present IS DISTINCT FROM missing`, its reversed `IS NOT DISTINCT FROM` comparison, and `missing IS NOT DISTINCT FROM missing` all returned SQL NULL. The upstream case expects TRUE, FALSE and TRUE respectively. The scalar NULL control returned its expected booleans. For `ELEMENT_DEFINITION_NAME_IS`, Omni rejected a quoted name and an unknown identifier during validation; a valid identifier reached an unsupported built-in (`Unimplemented`).

Both images rejected the tested `ARRAY_REDUCE`, `ARRAY_SORT`, VARIANT functions and array-valued `MIN` and `MAX`. The scalar and UNNEST-based controls succeeded. Neither array-function form produced a PROFILE plan. The direct key control returned Id 2 with both a Scan Seek Condition and a Distributed Union Split Range. Ordinary upsert changed the existing row inside the transaction and its rollback restored the original value. The two per-column `USING` cases stopped at the keyword.

## Positive language-feature controls

On December 2 JST, managed GoogleSQL, Emulator 1.5.59 and Omni LTS.3, r5.2 and r6 returned the expected values for five feature-gated queries. Each query isolates one construct. The INT64-to-JSON cast distinguishes the upstream flag settings even for a literal, while casting an existing JSON value to JSON succeeds under both settings. These batches record observed SQL behavior alongside public upstream gate locations rather than internal engine feature settings. The [SQL inputs](evidence/googlesql-feature-on-20261202/cases.json) and [results with upstream gate locations](evidence/googlesql-feature-on-20261202/results.json) record the tested scope.

A second batch tested nine more features on the same five engines. Each returned TRUE for exact NUMERIC arithmetic, INTERVAL extraction, star projection modifiers, SAFE calls, JSON keys, JSON removal, lax JSON conversion, dot product and a named argument. All accepted the named `mode` argument of `JSON_KEYS` and rejected `max_depth` as an argument name. The depth argument is positional. The [additional SQL](evidence/googlesql-feature-on-20261202/additional-cases.json) and [observations](evidence/googlesql-feature-on-20261202/additional-results.json) identify the upstream gate for each positive case.

A third batch found three more shared behaviors. All five engines selected the row at the unique maximum with aggregate `HAVING MAX`, omitted a NULL with `ARRAY_AGG(... IGNORE NULLS)`, and counted both input rows with 100 percent Bernoulli sampling. Managed and all three Omni versions also executed a pipe projection and reported an unsupported `ROW_NUMBER` built-in. Emulator rejected pipe syntax and analytic functions during analysis. Every engine accepted explicit grouping and rejected the tested `GROUP BY ALL`, `GROUPING SETS` and `QUALIFY` forms. The [SQL](evidence/googlesql-feature-on-20261202/grouping-cases.json) and [results](evidence/googlesql-feature-on-20261202/grouping-results.json) retain the upstream gate locations and diagnostics.

## Replay

Run from the repository root with Go, Docker and the repository's mise environment. The driver starts the selected image and uses a disposable GoogleSQL database. It checks case order, seed rows, rollback state, database removal and container cleanup. Per-case SQL errors remain in the JSON output so support can be compared again after a runtime update.

```sh
batch=knowledge/research/runtime-verification/evidence/googlesql-20261202
image=$(jq -r .image "$batch/omni-r6.json")
mise x -- python3 "$batch/probe.py" "$image" > result.json
```

This replay driver covers only the 74-step 2026.12.1 candidate batch on Omni. The three five-engine read-only positive-control batches under `evidence/googlesql-feature-on-20261202/` retain their SQL, any bindings, observations, dates, and container image IDs, but have no retained standalone runner and do not record an exact managed Spanner backend revision.

The [cases](evidence/googlesql-20261202/cases.json) include their SQL, IDs and prerequisites. The [driver](evidence/googlesql-20261202/probe.py) reuses the retained local Go producer. The [r6 receipt](evidence/googlesql-20261202/omni-r6.json) records row values, diagnostics, condition owners, fixture hash and platform manifest.
