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

On 2026-10-07 JST, nine discovered consumer projects spanning twelve Go modules
selected the published `github.com/apstndb/spanemuboost@v0.4.10-alpha.1`
(commit `3fd00169a00eff4dcfa1ff41a9a6cec3449f0acb`, module sum
`h1:5M7EVtL1YnYepW+dPty2tbIBc0uzZxnjDzlSoacweOo=`) in isolated worktrees or
frozen local snapshots, without replacing that dependency. Two separate
old-image baseline runs on the frozen `spanner-emulator-survey` snapshot
isolated catalog drift without adding consumer module selections.

The local survey reached the database and failed its catalog comparison. The default Spanner
Omni `2026.r4-lts` image exposed catalog metadata absent from that snapshot's
registry. The results below come from the October runs.

## Consumer results

| Consumer | Historical route and outcome |
| --- | --- |
| `execspansql` | Full suite passed (`602` `go test` pass events) across Emulator DDL, DML, query, and transport operations. |
| `spanner-mycli` | Non-core packages passed in the initial full run; the timed-out core package passed on rerun (`7,454` pass events). A separate local embedded-Omni `CREATE`/`INSERT`/`SELECT`/`DROP` probe passed on default `r4` and explicit `r3`. |
| `spannersh` | Integration-tagged suite passed (`130` pass events) against Emulator. |
| `spanpg` (`integration/pgtypeannotation`) | Emulator suite passed (`87` pass events; `1` known timestamp boundary skipped). |
| `kyu08/go-api-server-playground` | Full suite passed (`90` pass events), including its existing `NewEmulator` API route after upgrading from `v0.2.16` (raising the Spanner SDK from `v1.73.0` to `v1.82.0` and related transitive dependencies via Go MVS). |
| `spanalyzer` (`survey`) | Passed standalone with `GOWORK=off` (`393` pass events) using pinned Emulator `1.5.56` and Omni `2026.r2.1-beta`; `4` managed fixtures skipped. |
| `spanalyzer` (query generator and `tools`) | Standard suites passed (`307` and `256` pass events); the shared-runtime Omni runner passed both the plan-shape and query-generator integration packages. |
| `spanner-lock-lab` | Passed `67` unit events plus an `r4` transaction and read-validation scenario. Its `classiclab` module built with no test functions; its cloud-only runner was not exercised. |
| `memefish-lsp` local Omni harness | Executed `20` `r4` SQL probes (`13` SQL successes, `7` recorded SQL errors, `0` setup-invalid cases) and exited `0` because the diagnostic harness logs rejections rather than failing every rejected statement. |
| `spanner-emulator-survey` local snapshot | Recorded `202` pass events, `1` failed Omni catalog-drift test, and `3` skipped managed fixtures on default `r4`; both targeted old-image baseline runs passed. |

The counts include parent tests and subtests. The LSP harness records SQL
rejections as observations, including three transaction-control statements,
temporary CTAS, MERGE, an absent placement and an unsupported model. Its
process exit and its SQL results answer different questions.

The initial mycli run timed out after twelve minutes in the dump type
matrix, with 5,314 pass events. Rerunning the core package at parallelism
four with a 25-minute limit passed. It skipped the separate Omni smoke test.

The consumer set came from public pkgsite metadata and local module/import
scans. The receipt fingerprints the LSP and local survey source inventories, the
lock-lab working patch and the mycli probe. The survey patch captured zero
bytes. The inventories identify the files listed at capture time. Exact replay
of local additions requires the original files.

## Runtime identity and boundaries

Docker suites ran serially on Colima with attached-runtime and managed-test
environment variables cleared; no managed Spanner operations ran. Observed image
references covered Emulator `1.5.58`, local survey Emulator `1.5.56`, Omni
`2026.r4-lts`, and explicitly selected `2026.r3-beta` and `2026.r2.1-beta`.
Because the initial `execspansql` and `spannersh` runs preceded Docker-event
capture, their Emulator operations come from test logs while version `1.5.58` is
inferred from `v0.4.10-alpha.1`'s unchanged default and fixture source.

`spanalyzer` (`survey` and the shared-runtime runner) used tag-plus-digest
references so `v0.4.10-alpha.1`'s automatic startup selection still recognized
the older beta tags:

- Emulator `1.5.56@sha256:5b1e3607fe8574fb04144eeabfa54120559fb01968ffe3ffc0a9a8f6776fc454`.
- Omni `2026.r2.1-beta@sha256:ed31d9ee72eeee69cac78566eb3a6e72ee389b26234735f0ef449774cc006741`.

Tag-only references identify the selected release tag without pinning a platform
digest. Per-suite Docker event logs can include boundary events from the
preceding serial suite and do not alone establish ownership of unrelated
containers.

## Default-r4 catalog drift

On default Omni `2026.r4-lts`, the local survey's `TestDrift_OmniTableMetas`
connected and ran SQL before failing on unmodeled `r4` catalog fields:

- `COLUMN_OPTIONS.IS_INHERITED` and `LOCALITY_GROUP_OPTIONS.IS_INHERITED`.
- `SPANNER_SYS.ACTIVE_BATCH_OPERATIONS`.
- Query CPU/rows-scanned and transaction commit-latency/participants
  distribution columns and their JSON-string forms.

Two targeted baseline runs of `TestDrift_OmniTableMetas` on the same frozen
fixture passed: one retaining its original `v0.4.7` dependency and one pairing
`v0.4.10-alpha.1` with explicit Omni `2026.r2.1-beta`. Together they isolate the
catalog expectation that failed after a successful `r4` startup.

## Repeating the checks

The [suite receipt](evidence/spanemuboost-alpha-downstream-20261007/summary.json)
records the revision, module directory, Go toolchain, workspace mode and
command for the sixteen consumer runs. The two catalog controls record the
command, dependency version and exit status for the same local survey fixture.

For each alpha-selected module, check out its recorded revision, run
`GOWORK=off go get github.com/apstndb/spanemuboost@v0.4.10-alpha.1`, and verify the version,
checksum, and absence of a replacement with
`go list -m -json github.com/apstndb/spanemuboost` (whereas the `v0.4.7`
baseline control retains the snapshot's original dependency). Run each suite from its module directory in the recorded workspace mode.
The spanalyzer query generator and tools used the repository's go.work.
Run with Docker available, attached-runtime and
managed-test settings cleared, and `SPANEMUBOOST_ENABLE_OMNI_TESTS=1` set for
Omni suites.

To repeat the `spanner-mycli` smoke check from the public checkout, start
embedded Omni on the default `r4` image and repeat with the explicit `r3` tag:
in each run create a table, insert one row, select its marker by primary key,
verify the marker in CLI output, and drop the table. Replaying the local working
snapshots also requires their original local fixtures. See the
[November runtime upgrade](runtime-upgrades-20261108.md) for later defaults.
