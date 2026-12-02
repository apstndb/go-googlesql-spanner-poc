---
type: Research Note
title: Mixed mutation-count upper bounds for disjoint primary keys
description: Disjoint primary-key bounds and indexed mixed-transaction measurements on managed Spanner, Omni, and Emulator.
tags: [spanner, mutation-count, dml, primary-key, managed, omni, emulator, bounds]
status: draft
sources:
  - id: execution-order
    resource: https://docs.cloud.google.com/spanner/docs/dml-versus-mutations
    title: DML before buffered mutations and separate mutation limits
  - id: commit-statistics
    resource: https://docs.cloud.google.com/spanner/docs/commit-statistics
    title: Whole-transaction cumulative mutation counts
  - id: equality
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/operators
    title: Comparison semantics, NULL and codepoint string equality
  - id: initial-model
    resource: ../write-analysis/mixed-transactions-and-evidence-20261112.md
    title: Initial conservative relationship guard and retained managed replay
  - id: implementation
    resource: ../../../mutation_count_keys.go
    title: Mandatory literal equalities, typed keys and relationship guards
  - id: regressions
    resource: ../../../mutation_count_transaction_test.go
    title: Composite keys, normalization, partial keys and multi-stage guards
  - id: probe
    resource: ../../../tools/mutation-count-lab/mixed_transaction_integration_test.go
    title: Owned local runtimes, captured wire inputs and committed-key checks
  - id: observations
    resource: evidence/mixed-disjoint-keys-20261112/observations.json
    title: Compact dated counts, bounds, runtime identities and bootstrap failure
  - id: indexed-observations
    resource: evidence/mixed-indexed-mutations-20261201/observations.json
    title: Indexed DML and Mutation inputs and paired CommitStats from managed Spanner and Omni
---

# Mixed mutation-count upper bounds for disjoint primary keys

The feedback was checked against the implementation derived from main
`439bddbb9fa99b0df1d4f2c39e62c6c5e2175f17`. Its original `c38773c` example
still lost both the buffered upper bound and the combined upper bound solely
because the two stages targeted the same table. The November 12 model retained
the component upper sum when every related table passed a complete disjoint-key
proof. See [Current model](#current-model) for when the analyzer can also retain
the exact sum.

## Alternatives and scope

| Alternative | Benefit | Limitation and decision |
| --- | --- | --- |
| Always sum component uppers | Smallest implementation; accepts all predicates | Does not establish independence of FK/cascade/queue effects or stage-specific state; rejected |
| Keep every same-table total unknown | Preserves the original conservative guard | Discards useful finite bounds for explicitly distinct keys; replaced only in the proven subset |
| Prove complete key disjointness on isolated ordinary tables | Addresses the supplied example without interpreting general SQL | Selected; unknown keys and schema relationships retain the original fallback |
| Propagate old rows or execute predicates locally | Could cover expressions, parameters, ranges and cascades | Requires a substantially broader execution/state model; deferred |

The November 12 model reported `[0, sum(component uppers)]` for the selected
case. The DML statement and buffered-commit intervals and quota boundaries
remain separate. An unknown or overflowing component upper remains unknown.
A whole-transaction observation can narrow only the total.

The proof accepts literal INSERT keys, single full-key Mutation deletes,
ordinary explicit write keys, and mandatory unqualified `column = literal`
terms under AND in UPDATE/DELETE. Equality can be reversed; surrounding AND
filters can narrow the candidate row further. It compares the entire ordered
composite key, not a prefix or just the last column. INT64 wire encodings are
normalized before comparison, so `"01"` and SQL `1` cannot be declared disjoint.
The current scalar subset is INT64, STRING, BOOL and DATE; unsupported literal
forms or key types fail closed. Timestamp precision, SQL BYTES versus base64,
and float equality are not guessed from raw JSON.

Queues, FK relationships on either side, interleaved parents/children and
unmodeled schema history are excluded. Every related table and DML statement
must pass; a nonoverlapping first statement does not excuse an overlapping
later statement. Parameters, qualified identifiers, ranges, OR/NOT predicates,
INSERT SELECT and unresolved/default keys do not supply a complete proof.
Old-row or cardinality assertions never supply a missing predicate key.
UPDATE/DELETE cardinality remains an explicit fact; a complete equality is
used for nonoverlap only and does not silently assert that a row exists.

## Runnable feedback example

```sh
go run ./cmd/spanner-analyzer --mode mutation_count \
  --ddl testdata/mutation-count/transaction-disjoint.sql \
  --mutation-transaction-file testdata/mutation-count/transaction-disjoint.json \
  --mutation-facts-file testdata/mutation-count/transaction-disjoint-facts.json \
  --output json
```

The fixture updates `Events(Shard=1, Id=2)` and inserts `(1,3)` with only its
two primary-key columns. One affected DML row and its old Note are explicit
assertions. At the time of the probe, the DML interval was `[3,3]`, the buffered
interval `[2,2]`, and the combined interval `[0,5]`, with reason
`mixed_stage_disjoint_primary_keys_upper_bound`. Omitting the row-count fact
still leaves the DML and total upper bounds unknown.

## Current model

The November 12 section below records the model behavior at the time of that
probe. For that runnable example, the current analyzer reports `[5,5]`.
Retaining an exact mixed-transaction sum requires exact component counts and
provably disjoint complete primary keys on isolated ordinary tables.
If any shared table has secondary indexes, the exact-sum rule requires every
such index to be a DDL-declared global non-unique regular index without
filtering or stored columns and with exact per-stage effects. In that case,
no shared table may repeat a DML primary key, including unindexed shared
tables. Ambiguous index DDL histories also fall outside the indexed rule.
Index snapshots and other index categories with proven disjoint base keys keep
a zero lower bound alongside the summed upper bound. Related writes that fail
the disjoint-key proof, including same-key writes across stages, keep an
unknown combined upper bound. Explicit primary-key predicates establish
non-overlap only and never supply an affected-row count.

## Managed and Omni calibration, December 1

On December 1 JST, managed Spanner GoogleSQL on a free instance and Spanner
Omni `2026.r4-lts.3` (Linux ARM64) agreed across all 42 phase pairs in 14 test
cases. The [retained
observations](evidence/mixed-indexed-mutations-20261201/observations.json) pin
the Omni image by digest and include the DDL, transaction inputs, old-row
facts, and per-phase results. Every case executed a standalone DML commit, a
standalone buffered Mutation commit, and a combined mixed commit. Unmeasured
setup writes restored initial rows before each phase and seeded the standalone
Mutation phase with the post-DML row state. Every phase verified final row
contents, including full rollback on the `UNIQUE` conflict negative control.
Cleanup deleted both disposable databases and confirmed `NotFound` afterward.

| Case | DML-only | Mutation-only | Mixed |
| --- | ---: | ---: | ---: |
| Unindexed control | 3 | 4 | 7 |
| DML updates an indexed key, inserts with distinct, same new, or reused old index prefix on another base key | 5 | 5 | 10 |
| Both insert, both update, or DML update with an insert-path upsert | 5 | 5 | 10 |
| Update-path upsert or replace of an existing second row | 5 | 6 | 11 |
| Buffered delete of another row | 5 | 2 | 7 |
| DML delete then buffered insert | 2 | 5 | 7 |
| Same base key, or UNIQUE key release and reuse | 5 | 5 | 10 |
| UNIQUE key conflict | 5 | AlreadyExists | AlreadyExists |

For the distinct-prefix fixture, `Events(Shard INT64, Id INT64, Note
STRING(MAX), Label STRING(MAX))` uses non-null primary key `(Shard, Id)` and
`CREATE INDEX EventsByNote ON Events(Note)`. Seeding `(1, 2, 'old', 'seed')`,
updating `Note` to `'n'` via DML, and buffering an `Insert` of `(1, 3, 'new',
'y')` with one affected DML row and old `Note` `'old'` produces `[10,10]` in
the analyzer, matching the prefix controls that insert `'n'` or `'old'`.

DML `DELETE` followed by buffered `Insert` keeps `[0,7]` because the per-stage
DML delete cost remains an interval. `UNIQUE` key release and reuse on
disjoint base keys stays outside the exact-sum rule at `[0,10]`. Same-base-key
writes across stages fail the disjoint-key proof and keep an unknown combined
upper bound, so the measured `10` in this fixture does not generalize to a
static bound. `UNIQUE` key conflicts abort with `AlreadyExists` and produce no
`CommitStats`. The analyzer retains separate DML and buffered-mutation quota
boundaries.

## Local observations, November 12

The opt-in probe uses the host-platform manifest from `runtime_targets.json`,
captures actual SDK CommitRequest mutations, seeds outside measured commits,
and checks committed primary-key sets. It creates an owned container and a
random fixture database, then closes the clients and removes the container.
It never attaches to an endpoint or uses managed credentials.

| Case | Omni LTS.2 CommitStats | Modeled combined interval | Emulator 1.5.59 |
| --- | ---: | --- | --- |
| Feedback UPDATE plus disjoint key-only Insert | 5 | `[0,5]` | Commit and final keys succeed; statistics absent |
| UPDATE plus disjoint Update / Upsert / Replace | 6 each | `[0,6]` each | Same final keys; statistics absent |
| UPDATE plus disjoint Delete | 4 | `[0,4]` | Same final keys; statistics absent |
| DML INSERT plus disjoint Insert | 4 | `[0,4]` | Same final keys; statistics absent |
| DML DELETE plus disjoint Insert | 3 | `[0,3]` | Same final keys; statistics absent |
| Same primary key in both stages | 6 | `[0,unknown]` | Same final keys; statistics absent |
| Parameterized / unresolved composite-key component | 5 each | `[0,unknown]` each | Same final keys; statistics absent |
| DML releases a unique index key, buffered Insert reuses it on another PK | 9 | `[0,9]` | Same final keys; statistics absent |

Both corrected local runs pass all 11 cases. Emulator's missing CommitStats
provide no numerical agreement or zero-count evidence. An initial Emulator
bootstrap failed before any case because the probe redundantly attempted to
create the already bootstrapped instance. The corrected probe creates only
the fixture database; the failure and successful retry are distinct in the
compact receipt. Owned containers were removed after each run.

Reproduce from the repository root with the current workspace enabled:

```sh
export DOCKER_HOST="$(docker context inspect --format '{{.Endpoints.docker.Host}}')"
export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock
unset SPANNER_EMULATOR_HOST
SPANALYZER_MIXED_MUTATION_BACKEND=omni \
  go -C tools test -tags=integration -count=1 -timeout=7m -v \
  -run '^TestIntegrationMixedMutationPrimaryKeys$' ./mutation-count-lab
SPANALYZER_MIXED_MUTATION_BACKEND=emulator \
  go -C tools test -tags=integration -count=1 -timeout=7m -v \
  -run '^TestIntegrationMixedMutationPrimaryKeys$' ./mutation-count-lab
```

The November 12 measurements cover Omni and Emulator. The December 1
calibration above covers the tested mixed transactions on managed Spanner and
Omni. Earlier managed queue captures still replay offline. Same-key queue
interactions remain unresolved without a whole-transaction observation.
