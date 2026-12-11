---
type: Research Note
title: "SpanBolt and Cloud Spanner Emulator queue leases"
description: "Matched GoogleSQL probes of competing receivers, lease renewal, redelivery, and acknowledgment on SpanBolt 0.7.0 and Cloud Spanner Emulator 1.5.60."
tags: [spanner, spanbolt, emulator, queue, runtime]
status: draft
sources:
  - id: queue-reference
    resource: https://docs.cloud.google.com/spanner/docs/queues/queues-using
    title: "Spanner queue receive, renewal, and acknowledgment"
  - id: spanbolt-source
    resource: https://github.com/strise/spanbolt/blob/v0.7.0/crates/sql/src/queue.rs
    title: "SpanBolt v0.7.0 queue implementation"
  - id: emulator-source
    resource: https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/v1.5.60/backend/query/queue/queryable_queue_tvfs.cc
    title: "Cloud Spanner Emulator v1.5.60 queue TVFs"
  - id: observations
    resource: evidence/spanbolt-queue-lifecycle-20261211/observations.json
    title: "Paired resolved runtime and queue observations"
  - id: feature-observations
    resource: evidence/spanbolt-queue-lifecycle-20261211/feature-comparison.json
    title: "Earlier paired SQL feature observations"
---

# SpanBolt and Cloud Spanner Emulator queue leases

Short-window receives on an initially empty queue and probes right after lease expiration behave differently on SpanBolt 0.7.0 and Cloud Spanner Emulator 1.5.60. On SpanBolt 0.7.0, a 2-second receive opened before an insert returns zero rows because of a 10-second empty rescan, and a probe 0.4 s after lease expiry returns zero rows because of a 2.5-second grace interval. Emulator 1.5.60 delivered one message per trial when the two-second receivers were already open and delivered again after the first lease expired in the 11-second trial. Both engines deliver an already-available message to only one of two concurrent receivers in the tested short window, renew live leases, and remove a message on ACK, with different error or row behavior for superseded and unknown renewal tokens.

The queue comparison ran December 11, 2026, at 18:24:46–18:25:30 JST on SpanBolt 0.7.0 linux/arm64 and Cloud Spanner Emulator 1.5.60 linux/amd64. Each engine used GoogleSQL, four independently created multiplexed gRPC sessions, single-use strong streaming reads, and one fresh row per queue. SpanBolt used its default behavior. The arm64 Docker host ran the amd64 Emulator image under emulation. Image digests, times, SQL, status, and token-presence flags are in the [paired observations](evidence/spanbolt-queue-lifecycle-20261211/observations.json).

## Queue results

| Control | SpanBolt 0.7.0 | Emulator 1.5.60 |
| --- | --- | --- |
| Seed before two 2 s receives | 1 receiver got ID 1 (3/3 trials) | 1 receiver got ID 1 (3/3 trials) |
| Two 2 s receives ~150 ms before seed | 0 deliveries (3/3 trials) | 1 receiver got ID 1 (3/3 trials) |
| Empty queue with 11 s receive window | 1 delivery near 10 s rescan | 2 deliveries to different streams. Their lease expiration timestamps were 10.039 s apart, consistent with redelivery after the first lease expired. |
| Second session before lease expires | 0 rows | 0 rows |
| No renewal, receive at expiry +0.4 s and +3.1 s | 0 rows at +0.4 s, ID 1 (new token) at +3.1 s | ID 1 (new token) at +0.4 s, 0 rows at +3.1 s (already leased) |
| Renew from second session ~5 s before expiry | New token, +~4.99 s added to original expiry | New token, +~5.03 s added to original expiry |
| Retry superseded token or pass unknown token | `InvalidArgument` for both | 1 row each with the submitted token and no replacement. The tagged TVF returns SQL NULL for that field. |
| After renewal, receive at original expiry +0.4 s and +3.1 s | 0 rows at both | 0 rows at both |
| After renewal, receive at renewed expiry +0.4 s and +3.1 s | 0 rows at +0.4 s, ID 1 at +3.1 s | ID 1 at +0.4 s, 0 rows at +3.1 s (during next lease) |
| ACK by primary key after redelivery | First ACK succeeded (count 0, next receive empty), second ACK returned `NotFound` | Same observed results |

SpanBolt's tagged implementation defines a 10-second empty rescan and a 2.5-second grace interval as an implementation detail. On Emulator 1.5.60, the tagged TVF acquires and renews leases through a queue query manager. That path matches the observed exclusion and renewal results, even with the broader mock-lease description in the Emulator README. The SpanBolt 0.7.0 README lists `RECEIVE` as unavailable. Its tagged source and tested container execute `RECEIVE`. These observations cover the stated GoogleSQL cases on the two local images. [SpanBolt README](https://github.com/strise/spanbolt/blob/v0.7.0/README.md) · [Emulator README](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/v1.5.60/README.md)

## Reproduce

Create a fresh queue of the shape below for each scenario. The retained driver uses `QRace1..3`, `QSeed1..3`, `QWide`, `QExpiry`, and `QRenew`, keeping tokens in memory and binding the array from the first receiver when renewing.

```sql
CREATE QUEUE QExpiry (
  Id INT64 NOT NULL,
  Payload BYTES(MAX) NOT NULL
) PRIMARY KEY (Id);

INSERT INTO QExpiry (Id, Payload) VALUES (1, b'a');

SELECT * FROM RECEIVE_QExpiry(max_batch_size=>1, max_duration=>'1s');

SELECT * FROM RENEWLEASE_QExpiry(lease_tokens=>@lease_tokens);

SELECT COUNT(*) AS N FROM QExpiry;
```

Create distinct sessions A and B against the same database. For the competition test, start one streaming receive in each session with `max_duration=>'2s'`. For the initially empty test, start both streams, wait about 150 ms, and commit the insert, then repeat with `max_duration=>'11s'`. For expiry, have A receive, then have B run 1-second receives before expiry and starting at expiry +0.4 s and +3.1 s. In a separate queue, have C receive and D renew at original expiry minus 5 seconds, then use the original expiry and returned new expiry for the same two receive offsets. Pass `lease_tokens` as `ARRAY<STRING>`. Check ACK separately with the mutation API used in the probe.

```go
_, err := client.Apply(ctx, []*spanner.Mutation{
    spanner.Ack("QExpiry", spanner.Key{int64(1)}),
})
```

The driver emits JSONL with session aliases and token-presence flags. The retained JSON groups events by engine and adds the resolved OCI platform and manifest, Go build metadata, process exit status, and container termination observed in the runtime logs.

Run the exact [Go driver](evidence/spanbolt-queue-lifecycle-20261211/probe.go.txt) from the repository root. These commands reuse the repository's `tools` module with a scratch module file and pin the tested `spanemuboost` revision.

```sh
scratch="$(mktemp -d)"
cp tools/go.mod "$scratch/replay.mod"
cp tools/go.sum "$scratch/replay.sum"
cp knowledge/research/runtime-verification/evidence/spanbolt-queue-lifecycle-20261211/probe.go.txt "$scratch/probe.go"
(
  cd tools
  export GOWORK=off
  go mod edit -modfile "$scratch/replay.mod" \
    -require=github.com/apstndb/spanemuboost@v0.4.13-0.20261211090224-37f4c48f0526
  go build -mod=mod -modfile "$scratch/replay.mod" -o "$scratch/probe" "$scratch/probe.go"
)
unset SPANNER_EMULATOR_HOST SPANEMUBOOST_ENDPOINT_FILE
"$scratch/probe" spanbolt ghcr.io/strise/spanbolt:0.7.0@sha256:1b5c42c1558fee9179a664ccd69ccbb8bab4b28378759daf7497727aaa961644
"$scratch/probe" emulator gcr.io/cloud-spanner-emulator/emulator:1.5.60@sha256:2d74efc8c481ea7d8144aca5e3bbd3f6651b82036c2a52e181da9acca9c5d275
```

## Other paired SQL features

An earlier, separate [feature run](evidence/spanbolt-queue-lifecycle-20261211/feature-comparison.json) used the same two images. Its evidence includes container lifecycle times, resolved image manifests, and the [feature driver](evidence/spanbolt-queue-lifecycle-20261211/feature-probe.go.txt). The retained projection removes request IDs and lease token values from that driver's output. SpanBolt produced a seven-node point-read PLAN and one scanned row in PROFILE. For Emulator, the Go SDK's `AnalyzeQuery` returned `Internal` without a plan. PROFILE returned the row with an empty plan and no scan counter. Emulator accepted `UPDATE Items SET Status = DEFAULT WHERE Id = 1`, the explicit-return SQL UDF, and the vector index. SpanBolt returned `Unimplemented` for those three operations. The inferred-return UDF with a default argument returned `InvalidArgument` on Emulator and `Unimplemented` on SpanBolt. On HTML text `<b>hello</b>`, both matched `hello`, and Emulator also matched `b`.

```sql
CREATE TABLE Items (
  Id INT64 NOT NULL,
  Status STRING(32) DEFAULT ('new')
) PRIMARY KEY (Id);
INSERT INTO Items (Id, Status) VALUES (1, 'old');
SELECT Id FROM Items WHERE Id = 1;
UPDATE Items SET Status = DEFAULT WHERE Id = 1;

CREATE SCHEMA app;
CREATE FUNCTION app.add_offset(x INT64, delta INT64 DEFAULT 4)
RETURNS INT64 AS (x + delta);
SELECT app.add_offset(3);
CREATE FUNCTION app.inferred_offset(x INT64, delta INT64 DEFAULT 4)
AS (x + delta);

CREATE TABLE Vectors (
  Id INT64 NOT NULL,
  Embedding ARRAY<FLOAT32>(vector_length=>3)
) PRIMARY KEY (Id);
CREATE VECTOR INDEX VecIdx ON Vectors(Embedding)
WHERE Embedding IS NOT NULL OPTIONS (distance_type = 'COSINE');

CREATE TABLE HtmlDocs (
  Id INT64 NOT NULL,
  Body STRING(MAX),
  HtmlTokens TOKENLIST AS (TOKENIZE_FULLTEXT(Body, content_type=>'text/html')) HIDDEN
) PRIMARY KEY (Id);
CREATE SEARCH INDEX HtmlSearch ON HtmlDocs(HtmlTokens);
INSERT INTO HtmlDocs (Id, Body) VALUES (1, '<b>hello</b>');
SELECT Id FROM HtmlDocs@{FORCE_INDEX=HtmlSearch} WHERE SEARCH(HtmlTokens, 'hello');
SELECT Id FROM HtmlDocs@{FORCE_INDEX=HtmlSearch} WHERE SEARCH(HtmlTokens, 'b');
```
