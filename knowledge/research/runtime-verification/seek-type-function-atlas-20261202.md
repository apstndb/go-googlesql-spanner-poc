---
type: Research Note
title: Typed functions in Seek Condition and Split Range
description: GoogleSQL primary-key and function probes on two Spanner Omni images distinguish local key bounds, distribution predicates and residual filters.
tags: [spanner-omni, google-sql, query-plan, seekable-key-size, runtime-verification]
status: draft
sources:
  - id: functions
    title: GoogleSQL functions in alphabetical order
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/functions-all
  - id: types
    title: GoogleSQL data types and valid key column types
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-types
  - id: scan
    title: Scan operators
    resource: https://docs.cloud.google.com/spanner/docs/query-operators-leaf
---

# Typed functions in Seek Condition and Split Range

On a three-row INT64 primary key, `K=ABS(@p)` and `ABS(K)=ABS(@p)`
both returned the row K=2 for a binding of 2. The first Scan used a
Seek Condition and read one row. The second read all three rows, with the
same transformed equality appearing in Distributed Union's Split Range and
Filter Scan's Residual Condition. A Split Range in the plan alone therefore
does not establish which keys the leaf Scan can skip or which physical
splits were pruned.

## Results by expression

| Predicate or plan shape | Observation on these fixtures |
| --- | --- |
| Bare `K=@p` | All ten accepted primary-key types produced a leaf equality seek, raw Filter Scan width 0 and one scanned row. |
| `K=LOWER(@p)` vs `LOWER(K)=LOWER(@p)` | Both returned the same text key. The first read one row, the second three. DATE_TRUNC applied to DATE keys at DAY granularity had the same contrast. |
| `CAST(K AS INT64)` on INT64 | The redundant cast disappeared, leaving an equality seek. Casting the key to FLOAT64 or NUMERIC on both sides returned the same row with a residual and three reads. |
| `REGEXP_CONTAINS(K,'^b')` on STRING | OFF and AUTO extracted a STARTS_WITH seek, retained the regex residual, and read one row. ON retained the parameterized regex as a residual and read three. |
| `K LIKE 'b%'` and `STARTS_WITH(K,@p)` | LIKE kept the prefix seek under AUTO and read three rows under ON. STARTS_WITH retained a seek with the explicit parameter. ENDS_WITH remained a residual in the tested cases. |
| `IF(TRUE,Id,0)=@n`, n=2 | AUTO and OFF reduced the expression to an equality and read one of three rows. ON read all three with a residual. Filter Scan reported width 0 in all three modes. Moving IF to the bound side, as in `Id=IF(TRUE,@n,0)`, read one row in every mode. |
| Indexed generated column `H=SHA256(Name)` | With the index on H, `H=SHA256(@name)` read one matching row. Applying SHA256 to Name in a base-table scan read three for the same result. The index plan kept a null-safe leaf equality and an ordinary equality residual. |
| Time and UUID generators on the bound side | The timestamp key comparison with CURRENT_TIMESTAMP() kept a leaf seek. For the UUID key comparison with NEW_UUID(), the Split Range was true and the residual read all three rows. |
| Full-text SEARCH and approximate vector distance | SEARCH on the dedicated index displayed a Search Predicate child and a literal true Split Range in the basic case. An ANN lookup produced a leaf seek on an injected vector-index leaf ID. That seek does not identify an ordinary key inequality on the distance. |

## Scope and reproducibility

Both local GoogleSQL images ran on `linux/arm64`. The releases were `2026.r4-lts.3`
(`sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b`)
and `2026.r5.2`
(`sha256:7b8bcc80c16693536016fb75ea5d9a344119f3709364e06161ecbdd6f255bf21`).
The December 2 run fixed optimizer version 9 and tested AUTO_PARAMETER OFF,
AUTO and ON. It did not force a seek size. Managed Spanner was not run.

The [function index](evidence/seek-type-function-atlas-20261202/functions.tsv)
maps all 260 entries (257 names) in the GoogleSQL alphabetical reference to
tests. It counts separate entries for the DATE, TIMESTAMP and INTERVAL forms
of EXTRACT and the JSON and TIMESTAMP forms of STRING. The matrix samples
signatures and compositions. Of the 260 entries, 252 occurred in a query
that returned PROFILE successfully. This count includes constant folding
and a deliberately unreachable ERROR branch. A successful query need not
evaluate every function that appears in the SQL.

The remaining eight entries have no successful PROFILE. The two sequence
functions were rejected directly in WHERE. PENDING_COMMIT_TIMESTAMP was
rejected in a read. SESSION_USER had no available user identity. The three
AI functions returned Internal during PLAN acquisition, and ML.PREDICT had no
configured model. No inference requests were issued. These outcomes leave
the corresponding seek behavior undetermined.

Each release had 1,641 case entries. Across the three modes, 1,177 cases
returned PROFILE, one positive control returned PLAN only, 440 cases
returned errors, and 23 were skipped because the fixture or typed binding
was unavailable. Each case kept the same success/error/skip outcome across
the three modes. The releases agreed on returned IDs, normalized diagnostics
and the captured condition and counter fields. Error cases include deliberate
type mismatches, invalid cast inputs and original probes superseded by a
corrected comparison. The diagnostic dictionary groups the recorded messages.
E35 covers errors with an empty message and no captured status code. The
edge batch recorded the status separately for AI and model probes (E137–E138).

The repository retains SQL, fixtures and the shared projection of both
releases. The original per-image captures and the scripts that produced
this projection are held outside the repository. To check agreement
independently, replay a case on each pinned release.

**Replay a case.** Look up its batch and ID in the
[case matrix](evidence/seek-type-function-atlas-20261202/cases.tsv), then read
the AUTO columns for the seek targets, split ranges, operators that own
each condition, search targets and statement-wide rows read. A dash in
`AUTO_residual_owners` means no child link labeled `Residual Condition`.
For example, `extended/24` reads three rows and evaluates its aggregate
comparison in a separate Filter. Its `Condition` owner appears in
`AUTO_condition_owners` and plan P895. Look up the OFF, AUTO and ON records in the
[plan dictionary](evidence/seek-type-function-atlas-20261202/plans.tsv) or
[diagnostics](evidence/seek-type-function-atlas-20261202/diagnostics.tsv).
For ordinary probes create the table in the
[fixture definitions](evidence/seek-type-function-atlas-20261202/fixtures.json)
with `Id INT64 NOT NULL, K <ddl> NOT NULL`. Look up the table name, DDL
type and seed values under `ordinary[target_fixture]` and the primary key
under `accepted_table_primary_key[target_fixture]`. A null primary key
entry means that setup produced no seeded table. Number Id from zero.
If the predicate uses `@p`, bind the second SQL value from
`ordinary[parameter_type_or_fixture]` with its native GoogleSQL type.
To obtain the binding, run `SELECT <second SQL value>` and pass the first
column back as a typed parameter (`spanner.GenericColumnValue` in Go). For
example, `base/868` binds an INTERVAL this way even though the INTERVAL
fixture has no stored table. The parameter and target fixture can have
different types. For protocol
types, supply `testdata/protos/complex/complex_descriptors.pb` and create
the proto bundle for `examples.user.User` and `examples.user.User.UserType`
before creating their tables.

```sql
@{OPTIMIZER_VERSION=9,AUTO_PARAMETER='AUTO'}
SELECT Id FROM TInt WHERE ABS(K)=ABS(@p) ORDER BY Id;
```

For the special2, edge and witness batches use the full query in the case
matrix, the corresponding setup statements in the fixture definitions and
the same statement hints. The witness batch binds `@name` to `'b2'` and `@n` to `2`.
In the plan dictionary, an empty result is marked `[]`. The PLAN-only
control has `n/a` for returned IDs and a blank scan count. For ordinary
scans the condition rows name the owning operator and Scan
target. For search, graph and ANN plans, inspect each owner separately. For
example, the seek on Docs in `special2/32` fetches the base row after
the index search. A graph plan can also contain a Bloom filter on a join
input or a seek guarded by a constant expression.

Ordinary primary keys accepted BOOL, INT64, FLOAT64, NUMERIC, STRING, BYTES,
DATE, TIMESTAMP, UUID and the descriptor-backed enum. FLOAT32, ARRAY, JSON
and a message PROTO could be stored on tables keyed by Id. ARRAY and message
equality were rejected in the direct controls. INTERVAL and STRUCT were
rejected as stored column types but could be constructed within queries.
A generated, stored, hidden TOKENLIST was rejected as a primary key. The fixture
definitions include this DDL and the returned error under
`additional_ddl_probes.witness`. Hidden token columns were used by the
search index. Graph elements and paths were
constructed within a property graph. The fixtures measure plan eligibility
on small tables, without controlling physical split placement or latency.
