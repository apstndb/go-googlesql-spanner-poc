---
type: Research Note
title: "Cloud Spanner Emulator 1.5.60 verification"
description: "The v1.5.59 to v1.5.60 source delta and paired linux/amd64 probes of change streams, JSON DML, database options, foreign keys, vector indexes, and queues."
tags: [spanner, emulator, release, runtime, source-audit]
status: draft
sources:
  - id: release
    resource: https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/releases/tag/v1.5.60
    title: "Official v1.5.60 release"
  - id: ledger
    resource: evidence/emulator-1.5.60-20261208/file-ledger.json
    title: "All 250 changed source files"
  - id: replay
    resource: evidence/emulator-1.5.60-20261208/replay.json
    title: "Paired endpoint and registry receipt"
  - id: upstream-issue-observations
    resource: evidence/emulator-1.5.60-20261208/upstream-issue-observations.json
    title: "GoogleSQL reproduction inputs and observed outcomes for issues #419–#428"
---

# Cloud Spanner Emulator 1.5.60 verification

The paired replay ran on December 8, 2026, from 09:24:56 to 09:27:29 JST.
At the time of the check, both the public `1.5.60` and `latest` container
tags resolved to the same `linux/amd64` image. The paired probes ran amd64 images on a Linux arm64 Docker VM under architecture
translation. [Replay receipt](evidence/emulator-1.5.60-20261208/replay.json)

## Source scope

`v1.5.59` is `d357ec1d2b08ae92ce1da4c5078de82fda0c07ab` and `v1.5.60` is
`e94c1ee2db4702425c1b072955bb3671b993021b`. The two-commit range (the
Copybara import `716c98396da36592355f8a60011a91a761a20fd8` and its
merge) spans 250 files, 12201 insertions, and 1364 deletions.

Every changed file is listed in [file-ledger.json](evidence/emulator-1.5.60-20261208/file-ledger.json).
`MODULE.bazel` updates only the Go SDK from 1.26.9 to 1.26.11, while the
GoogleSQL pin remains `2026.7.2` and embedded PostgreSQL remains 11.10.
The release image base moves from `gcr.io/distroless/cc-debian12` to
`gcr.io/distroless/base-nossl-debian13`.

## Images

| Tag | Manifest | Platform |
| --- | --- | --- |
| `gcr.io/cloud-spanner-emulator/emulator:1.5.59` amd64 pin | `sha256:f9212d99a52ee9bf39b6e4b397eab09b90d87327dca7a985110801456b40dc9d` | linux/amd64 |
| `gcr.io/cloud-spanner-emulator/emulator:1.5.60` and `latest` | `sha256:2d74efc8c481ea7d8144aca5e3bbd3f6651b82036c2a52e181da9acca9c5d275` | linux/amd64 |

The 1.5.60 image config was created at `2026-12-07T18:39:45Z`, and the
release was published at `2026-12-07T19:51:51Z`.

## Paired results

The replay ran ten workloads on separate containers and retained 217
observations, including stop markers for the four workloads that reached
a harness deadline on 1.5.59. The harness did not check process state after those deadlines. Each workload record
retains the exact SQL, status, and result values. [Evidence directory](evidence/emulator-1.5.60-20261208/)

| Case | 1.5.59 | 1.5.60 |
| --- | --- | --- |
| GoogleSQL `CREATE TABLE` with a duplicate column and `DEFAULT` | The control `SELECT` succeeded. The duplicate-column DDL reached the 8-second deadline. | `FailedPrecondition`, `Duplicate column name t2.a.` The following `SELECT` succeeded. |
| PostgreSQL duplicate column and `DEFAULT` | The control `SELECT 1::text` succeeded. The duplicate-column DDL reached the 30-second deadline. | `FailedPrecondition`, `Duplicate column name t2.a.` The following `SELECT` succeeded. |
| GoogleSQL JSON field and subscript `UPDATE` | `InvalidArgument`. The stored JSON stayed `{"a":1,"b":[10,20]}`. | Field and subscript updates, removal of a member using SQL `NULL`, initialization of a SQL `NULL` column, and the subscript assignment in `ON CONFLICT DO UPDATE` all persisted. |
| PostgreSQL JSONB subscript `UPDATE` | Persisted the same JSON text as 1.5.60, including a negative index and a SQL `NULL` member stored as JSON null. | Same stored values. The release adds a conformance test. |
| `default_transaction_isolation` and `default_read_lock_mode` | GoogleSQL reports the option as unknown. PostgreSQL reports it as unsupported. | Both dialects accept `repeatable read` and `optimistic`. `INFORMATION_SCHEMA.DATABASE_OPTIONS` lists both. `GetDatabaseDdl` printed only `default_read_lock_mode`. |
| Change stream boolean options | `exclude_insert = true` was absent from `CHANGE_STREAM_OPTIONS`. | The row is `exclude_insert:TRUE`. |
| Change stream option set to `NULL` | `value_capture_type` stayed `NEW_ROW`. DDL printed the `NULL` options. | `value_capture_type` disappeared. DDL omitted the reset options and kept `retention_period = '36h'`. |
| `DROP COLUMN` tracked by `FOR ALL`, the whole table, and one column | The error names `CS_All`, `CS_Users`, and `CS_Name`. | The error names only `CS_Name`. Dropping the unlisted `Age` column succeeded on both images. |
| `DROP TABLE` after `ALTER CHANGE STREAM ... SET FOR` another table | Rejected because stream `s` still tracked `a`. | The drop succeeded. |
| Change stream `FOR` a synonym | Accepted. DDL contains `FOR syn_t_syn`. | `FailedPrecondition`. |
| `ALTER TABLE ... RENAME` while change streams track the table | DDL still names `b`. | DDL names `b2` for both streams. |
| `ON DELETE SET NULL` | GoogleSQL fails at the `SET` token. PostgreSQL returns `Requested foreign key action is not supported.` | The child value becomes NULL in both dialects. In GoogleSQL, a `NOT NULL` referencing column is rejected and `DELETE_RULE` is `SET NULL`. |
| PostgreSQL `USING ScaNN` | `Setting access method is not supported`. | `information_schema.indexes` reports `vec_f32:ScaNN`. A 2-element vector is rejected on both images. |
| Unary `ExecuteSql` of a queue RECEIVE TVF, both dialects | Returned the inserted payload. | `Queue receive queries must be executed via ExecuteStreamingSql.` |
| `INSERT` while `disable_send = true`, both dialects | Succeeded. | Rejected because the queue has `disable_send` set. |
| GoogleSQL streaming RECEIVE with `disable_delivery = true` | Returned both queued rows. | Returned no rows. After re-enabling delivery, RECEIVE returned row 2, which was inserted during the pause. |
| PostgreSQL `'{}' IS JSON` | The statement reached the 15-second deadline. | `InvalidArgument`, `Unsupported PostgreSQL expression type: JsonIsPredicate`. |

On 1.5.59, the GoogleSQL `INFORMATION_SCHEMA.REFERENTIAL_CONSTRAINTS`
query reached its 15-second deadline after the `ON DELETE SET NULL` DDL
failed. The workload stopped before the `NOT NULL` case and final control.
The dedicated queue workloads completed on both images. The GoogleSQL
follow-up repeated the workload with a receive after re-enabling
delivery. Streaming RECEIVE returned the initial payload in both
dialects before the options were applied.

## Upstream issues verified on v1.5.60

Follow-up probes ran on December 8, 2026 JST using GoogleSQL on the same pinned v1.5.60 amd64 image. The [retained observations](evidence/emulator-1.5.60-20261208/upstream-issue-observations.json) contain the SQL, RPC statuses, and relevant rows or DDL excerpts under each issue number, keyed as `issues.<number>`.

| Upstream issue | Observed result on Emulator v1.5.60 |
| --- | --- |
| [#419](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/419) | `CREATE TABLE` with `columnar_policy='disabled'` succeeded. Querying `INFORMATION_SCHEMA.TABLE_OPTIONS` returned `InvalidArgument` (`Table not found`). `GetDatabaseDdl` omitted the option. |
| [#420](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/420) | A direct query of `INFORMATION_SCHEMA.INDEX_OPTIONS` returned `InvalidArgument` (`Table not found`). |
| [#421](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/421) | Selecting `IS_INHERITED` from `INFORMATION_SCHEMA.COLUMN_OPTIONS` returned `InvalidArgument` (`Unrecognized name: IS_INHERITED`). |
| [#422](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/422) | The property-only `OPTIONS(description='id')` clause returned `InvalidArgument` (`OPTIONS clause is not supported for property definitions`). |
| [#423](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/423) | `DEFAULT LABEL OPTIONS(description='thing')` returned `InvalidArgument` (`OPTIONS clause is not supported for labels`). |
| [#424](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/424) | Setting `score_version=1` succeeded. The `DATABASE_OPTIONS` query returned zero rows, and `GetDatabaseDdl` emitted `score_version = ''`. |
| [#425](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/425) | All ten direct queries of the listed privilege and role grant views returned `InvalidArgument` (`Table not found`). The probe tested view availability. |
| [#426](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/426) | For the tested key permutation, the valid child tuple `(2,3,1)` returned `FailedPrecondition`. The invalid tuple `(3,1,2)` committed and appeared in the orphan query. The alternate child primary key passed both controls. |
| [#427](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/427) | Both child tables were created. The first child rejected a missing parent key, but the second accepted it and the orphan query returned `(100,999)`. The child with a distinct name rejected the same invalid insert. |
| [#428](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/issues/428) | Graph creation with `validate_element_key_uniqueness=true` succeeded for `KEY(Name)` even though `Name` had duplicate values and no unique index. The exported DDL and graph metadata omitted the option. |

## Source changes not executed

The runtime replay did not exercise lease renewal or expiry, or the conformance test teardown fix.

The file ledger also records PostgreSQL `REINDEX INDEX CONCURRENTLY`,
approximate distance functions, regexp and `to_char` limits, join and
grouping fixes, and a `ModelEvaluator::Embed` API with no SQL caller in
this tree. Those statements were not sent to either image.

## Reproduce

Use the [retained probe](evidence/emulator-1.5.60-20261208/probe.go.txt)
from the repository's `survey` module at
`52a343ed1d0316c3f51714766cb0278cb7be1a33`. Set `evidence` to the
absolute path of the evidence directory and run in a Docker environment
supporting `linux/amd64` containers:

```sh
evidence=/absolute/path/to/evidence/emulator-1.5.60-20261208
scratch="$(mktemp -d)"
cp "$evidence/probe.go.txt" "$scratch/probe_test.go"
DOCKER_DEFAULT_PLATFORM=linux/amd64 GOWORK=off AUDIT_OUT="$scratch/raw" \
  go test -v -count=1 -timeout 20m "$scratch/probe_test.go"
python3 "$evidence/verify.py" "$scratch/raw" "$scratch/observations"
```

The verifier normalizes temporary identifiers and checks paired SQL,
reported errors, and stored values. Both existing `spanner-query-gen`
Emulator integration tests also passed against 1.5.60 (nine subcases)
when overriding only the image selector via a Go overlay.

The default registry remains on 1.5.59 for both platforms; using the
1.5.60 AMD64 digest explicitly allows testing it while the published
container tag lacks a native ARM64 image.
