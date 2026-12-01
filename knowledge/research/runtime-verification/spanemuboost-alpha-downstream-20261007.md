---
type: Research Note
title: "spanemuboost v0.4.10-alpha.1 downstream compatibility, 2026-10-07"
description: "Published-alpha tests across nine consumer projects, separating runtime compatibility from r4 catalog drift and diagnostic SQL rejection."
tags: [spanemuboost, downstream, emulator, spanner-omni, compatibility]
status: draft
sources:
  - id: release
    resource: https://github.com/apstndb/spanemuboost/releases/tag/v0.4.10-alpha.1
    title: "Published prerelease"
  - id: results
    resource: evidence/spanemuboost-alpha-downstream-20261007/summary.json
    title: "Selected dependency, consumer revisions, commands and outcomes"
---

# Published alpha downstream compatibility

On 2026-10-07 JST, nine discovered consumer projects, containing twelve Go
modules, were tested in isolated worktrees or frozen local snapshots against
the published `github.com/apstndb/spanemuboost@v0.4.10-alpha.1`. Its source is
`3fd00169a00eff4dcfa1ff41a9a6cec3449f0acb`, with module sum
`h1:5M7EVtL1YnYepW+dPty2tbIBc0uzZxnjDzlSoacweOo=`. No test graph replaced that
module with a local source checkout.

Runtime startup and the exercised client routes succeeded. One local-only
survey gate fails because the new default Omni r4 catalog contains metadata
that its registry does not model. This observation does not establish a stable
API promise or universal SQL support.

## Consumer results

| Consumer | Verified route and outcome |
| --- | --- |
| execspansql | Full tests passed: 602 Test/subtest pass events, including Emulator DDL, DML, query and transport operations. |
| spanner-mycli | Core package rerun passed with 7,454 pass events; other packages passed in the initial full run. A separate embedded-Omni DDL/DML/SELECT/DROP probe passed on default r4 and explicit r3. |
| spannersh | Integration-tagged tests passed: 130 pass events, including Emulator GoogleSQL and PostgreSQL. |
| spanpg integration/pgtypeannotation | Emulator tests passed: 87 pass events; one known timestamp boundary skipped. |
| kyu08/go-api-server-playground | Full tests passed: 90 pass events, including its existing NewEmulator API route. |
| spanalyzer survey | Independently tested with GOWORK=off: 393 pass events, using pinned Emulator and Omni r2.1; four managed fixtures skipped. |
| spanalyzer query generator and tools | Normal suites passed with 307 and 256 pass events. The existing shared-runtime Omni runner also passed both plan-shape and query-generator integration packages. |
| spanner-lock-lab | 67 unit pass events and a successful r4 transaction/read-validation scenario. Its classiclab module builds but has no test functions; its cloud-only runner was not exercised. |
| memefish-lsp local Omni harness | Twenty r4 SQL probes executed: thirteen success responses, seven recorded errors, no setup-invalid cases. This diagnostic harness logs rejection rather than failing every rejected statement. |
| spanner-emulator-survey local snapshot | 202 pass events and one failed Omni catalog drift test; three managed fixtures skipped. Both old-image comparison runs passed. |

Counts include parent tests and subtests. They are not unique assertions and
must not be added across repeated runs. Public pkgsite metadata and local
module/import scans define the discovered set; private or unindexed consumers
may exist. The receipt identifies the LSP harness and the two local working snapshots. Their base commits alone cannot reconstruct the local additions.

## Runtime identity and boundaries

Docker suites ran serially on Colima. Known attached-runtime and managed-test
environment variables were cleared; no managed Spanner operations were run.
Observed refs include Emulator `1.5.58`, local survey Emulator `1.5.56`, Omni
`2026.r4-lts`, and explicitly selected `2026.r3-beta` and `2026.r2.1-beta`.
The first execspansql/spannersh runs preceded Docker-event capture: their real
Emulator operations are log evidence, while version 1.5.58 is inferred from
the selected alpha's unchanged default and their fixture source.

The spanalyzer survey and shared-runtime runner used tag-plus-digest refs:

- Emulator `1.5.56@sha256:5b1e3607fe8574fb04144eeabfa54120559fb01968ffe3ffc0a9a8f6776fc454`.
- Omni `2026.r2.1-beta@sha256:ed31d9ee72eeee69cac78566eb3a6e72ee389b26234735f0ef449774cc006741`.

These old beta refs retain a recognizable tag, allowing alpha's automatic
startup selection to work. Docker events record temporal observations during
each suite, including possible boundary events from the preceding suite;
they alone do not establish ownership of unrelated containers.

## Default-r4 catalog drift

The local survey's `TestDrift_OmniTableMetas` connects and runs SQL, then
fails on unmodeled r4 catalog fields:

- `COLUMN_OPTIONS.IS_INHERITED` and `LOCALITY_GROUP_OPTIONS.IS_INHERITED`.
- `SPANNER_SYS.ACTIVE_BATCH_OPERATIONS`.
- Query CPU/rows-scanned and transaction commit-latency/participants
  distribution columns and their JSON-string forms.

The same frozen fixture passed with its original v0.4.7 dependency and with
v0.4.10-alpha.1 plus an explicit Omni r2.1-beta image. Both controls ran only
`TestDrift_OmniTableMetas`. This isolates the catalog expectation that failed
after a successful r4 startup.

## Other qualifications

The initial mycli full run timed out at twelve minutes in the dump type matrix
with forced parallelism one, after 5,314 pass events and no individual assertion
failure. Rerunning only the timed-out core package with parallelism four and a
twenty-five-minute limit passed in approximately 64 seconds. Its extra local
Omni probe was excluded because both runtime cases had already passed.

The LSP harness's seven errors were transaction control through Query API,
temporary CTAS through Query API, MERGE, a nonexistent placement, and
unsupported models. Its process exit zero establishes probe execution and
cleanup, not support for those SQL operations.

The external consumer started with spanemuboost v0.2.16. Go minimal version
selection also raised its Spanner SDK from v1.73.0 to v1.82.0 and other
transitive dependencies. Its successful tests cover that resolved graph.

## Repeating the checks

The [suite receipt](evidence/spanemuboost-alpha-downstream-20261007/summary.json)
gives the base commit, module directory, Go toolchain, workspace mode and
command for each suite. At that revision select the published alpha in the
test module and check the version, checksum and absence of a replacement
with `go list -m -json github.com/apstndb/spanemuboost`. Run each command
from its module with Docker available and managed-test and attached-runtime
settings cleared. The Omni suites enabled `SPANEMUBOOST_ENABLE_OMNI_TESTS=1`.
The two catalog controls share the local survey fixture described above.

The mycli smoke test added a local test to the public checkout. To repeat
its assertion, start embedded Omni with the default image, then repeat with
the explicit r3 tag. In each run create a table, insert one row, select its
marker by primary key, check the marker in the CLI output and drop the table.
For local working snapshots, reproducing the exact command also requires the
original fixture. Tag-only observations identify the selected release but
leave its platform digest unknown.

See the [November runtime upgrade](runtime-upgrades-20261108.md) for later
defaults.
