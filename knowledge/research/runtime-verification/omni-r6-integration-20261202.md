---
type: Research Note
title: Remote function plans on Omni LTS.3, r5.2 and r6
description: Three-suite integration results and 18 remote function PLAN requests compared on pinned Linux arm64 images, with a separate review of the December 1 managed documentation.
tags: [spanner-omni, remote-function, query-plan, runtime-verification]
status: draft
sources:
  - id: receipt
    title: Image digests, suite outcomes and remote function results
    resource: evidence/omni-r6-integration-20261202/receipt.json
  - id: fixture
    title: Remote function DDL and both query forms
    resource: ../../../tools/spanner-query-plan-shape/remote_function_cases.go
  - id: matrix
    title: PLAN requests and operator assertions across optimizer versions
    resource: ../../../tools/spanner-query-plan-shape/remote_function_omni_test.go
  - id: mirror
    title: December 1 managed Spanner documentation changes
    resource: https://github.com/apstndb/spanner-docs-mirror/commit/dd0965a4c42deb097a71025b29234d0309c5d45f
---

# Remote function plans on Omni LTS.3, r5.2 and r6

## Integration results

On LTS.3, both input forms produced one named `spanalyzer_remote.remote_add` TVF per plan at every optimizer version from 1 through 9. On r5.2 and r6, every request reached `AnalyzeQuery` and returned gRPC `Internal` with an empty description. The fixture created its schema successfully. It only requested plans, so remote endpoint execution and the cause of the planner error remain unverified.

| Linux arm64 image | Literal input, v1–9 | Table input, v1–9 | Plan-shape suite | Query generator | Schema reconstruction |
| --- | --- | --- | --- | --- | --- |
| 2026.r4-lts.3 | 9 plans | 9 plans | Pass | Pass | Pass |
| 2026.r5.2 | 9 Internal | 9 Internal | Fail | Pass | Pass |
| 2026.r6 | 9 Internal | 9 Internal | Fail | Pass | Pass |

A December 3 JST clean-tree replay at commit `0ca88ff` reproduced the December 2 r6 row on Linux arm64. [Replay results](evidence/omni-r6-integration-20261202/replay-20261203.json)

The first r6 run also exposed two differences from the LTS.3 profile. For a missing `SECURE_CONTEXT` key, r6 reported `Missing secure parameter: key` at v1–9, just as r5.2 did. LTS.3 reported an unsupported built-in. For the GQL short `EXISTS` query, the number of Aggregate operators at v6–9 was three on r5.2 and r6 and two on LTS.3. All three images produced three at v1–4 and one at v5. The r6 profile now checks both observed behaviors. The remote-function test continues to require a successful plan.

## Reproduction

Run each task from the repository root. It starts a shared container and runs all three suites even if plan-shape fails. The unqualified task selects LTS.3.

```sh
mise run verify-omni-integration
mise run verify-omni-r5-integration
mise run verify-omni-r6-integration
```

The two inputs use the same [remote function DDL](../../../tools/spanner-query-plan-shape/remote_function_cases.go):

```sql
SELECT spanalyzer_remote.remote_add(1, 2) AS total;
SELECT InputId, spanalyzer_remote.remote_add(X, Y) AS total FROM RemoteFunctionInputs;
```

The [PLAN test](../../../tools/spanner-query-plan-shape/remote_function_omni_test.go) sets the optimizer version for each request and checks the named TVF in successful plans. All runs used spanemuboost v0.4.12. LTS.3 and r5.2 are the comparison runs from earlier on December 2 JST. Only Linux arm64 was executed. The [runtime registry](../../../runtime_targets.json) also pins the Linux amd64 manifest for each image. The [receipt](evidence/omni-r6-integration-20261202/receipt.json) records the run provenance and outcomes.

## December 1 managed documentation

The [mirror commit](https://github.com/apstndb/spanner-docs-mirror/commit/dd0965a4c42deb097a71025b29234d0309c5d45f) changed ten managed Spanner documentation pages plus two mirror bookkeeping files. This comparison covers documentation. The runtime probes used local Omni images.

- The ML tutorials now use `gemini-3.8-flash`, a global or supported multi-region endpoint, and `default_batch_size = 1`. They clarify service-agent setup for PostgreSQL, cross-project endpoint permissions, and IAM propagation. Those examples use `CREATE MODEL` and `ML.PREDICT`; the Omni test plans a function declared with `LANGUAGE REMOTE`.
- The Cassandra guide describes named schemas as keyspaces, strong consistency, supported CQL functions and lightweight transaction restrictions. For GoogleSQL DDL, it documents changing or clearing `cassandra_type` and configuring row TTL with `cassandra_ttl_mode`, an optional `cassandra_default_ttl`, a nullable expiry timestamp and a zero-day row deletion policy. It also expands adapter IAM and monitoring guidance.
- The instance and performance guides add the Finland–Sweden dual region, `dual-region-europe-north1`. Monitoring guidance covers filtering instance-partition metrics by `instance_config`. The audit logging guide removes the Key Visualizer `ListScans` listing.
