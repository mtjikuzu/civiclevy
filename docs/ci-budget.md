# CI time budget

CI runs every check in one job with a 10-minute limit. Pull requests run the
full job including the SonarQube Cloud scan and quality gate. Main pushes run
build and tests without Sonar; a nightly schedule and manual runs do the full
main analysis. Use the job's start and finish times in GitHub Actions to
measure the total, excluding queue time.

## Baseline

On 26 December 2026 the [main job at `d760d668`](https://github.com/mtjikuzu/civiclevy/actions/runs/51927994967/job/160550304442)
ran from 09:25:59 to 09:34:59 UTC.

| Measurement | Wall seconds |
| --- | ---: |
| Full job | 540 |
| `go test` | 327 |
| SonarQube Cloud scan | 99 |
| All other work | 114 |

## Sealed template results (A0d)

On 26 December 2026, the A0d merge commit with the Accounting store
changes ran `go test` in **197 seconds**, 73 seconds less than its main
baseline and 33 seconds under target. Each pair compares a main commit
with the pull request merge commit built against it. Test times come
from each run's `ci-times.json` artifact.

| Run | Test seconds | Full job seconds |
| --- | ---: | ---: |
| [Before, main at `be6f1976`](https://github.com/mtjikuzu/civiclevy/actions/runs/51949176671/job/160616984624) | 270 | 524 |
| [After, merge at `2bec1f2b`](https://github.com/mtjikuzu/civiclevy/actions/runs/51950513873/job/160621145386) | 197 | 356 |
| [Earlier baseline, main at `2893c2e0`](https://github.com/mtjikuzu/civiclevy/actions/runs/51947426987/job/160612613283) | 339 | 587 |
| [Earlier merge at `50d2b667`](https://github.com/mtjikuzu/civiclevy/actions/runs/51949152499/job/160616910842) | 295 | 502 |

The earlier merge missed the target by 65 seconds. Run times varied even
for unchanged packages. `internal/registration` was the longest package
in both merge runs (192.692 seconds earlier and 126.723 seconds later).
The next CI recovery item, **Reduce registration test time**, should
profile its slowest tests and their setup.

## Fresh build and lint caches

On 27 December 2026 the 16 most recent successful jobs before this change
ran for a median of **492 seconds** (390 to 593). The test step is CPU-bound
on the four-CPU runner. In one sampled run the CPUs were at least 96% busy
from ten seconds into the step until registration finished, and the
throwaway PostgreSQL server used 473 of the step's roughly 800 CPU seconds.
About two fifths of its busy backend time went to the `CREATE DATABASE` and
`DROP DATABASE` statements behind each test's private clone, a cost that
grows with the number of relation files in the template. Every top-level
test already runs in parallel, and no real-time sleep in a test lasts
longer than 50 milliseconds.

The other large cost was work CI repeated on every run. setup-go saved its
build cache once per dependency set and golangci-lint-action once per week,
so vet, lint and the coverage build redid every package changed since then.
CI now restores the newest main commit's build and lint results, keeps
modules in a cache keyed by `go.mod` and `go.sum`, and saves only from main
after trimming the build entries that run did not use. It also turns off
autovacuum on the throwaway database and pulls the database image while the
checks run.

Each column below is one run of the same workflow on the pull request.
The cold run had no cache to restore, so it shows the first main run after
this change and after a cache eviction. The warm run repeated an unchanged
commit. The incremental run changed `internal/registration`, the largest
package, as most ledger items do. In the core change run, main had changed
`internal/countrypack`, which Registration, Filing and Accounting all
import, since the restored build.

| Step (seconds) | Before, median of 16 (range) | [Cold](https://github.com/mtjikuzu/civiclevy/actions/runs/52129673752/job/161193296147) | [Warm](https://github.com/mtjikuzu/civiclevy/actions/runs/52129673752/job/161197488555) | [Incremental](https://github.com/mtjikuzu/civiclevy/actions/runs/52131764981/job/161200058534) | [Core change](https://github.com/mtjikuzu/civiclevy/actions/runs/52132938174/job/161203809185) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Full job | 492 (390 to 593) | 522 | 347 | 316 | 526 |
| Start test database | 11 (6 to 13) | 0 | 0 | 1 | 0 |
| Set up Go and restore caches | 5 (4 to 9) | 1 | 10 | 10 | 8 |
| `go vet` | 33 (27 to 45) | 69 | 3 | 13 | 43 |
| golangci-lint | 64 (54 to 84) | 75 | 8 | 25 | 38 |
| `go test` | 256 (193 to 340) | 272 | 221 | 169 | 336 |
| Save caches | 0 | 5 | 0 | 5 | 0 |
| SonarQube Cloud scan | 85 (62 to 128) | 80 | 82 | 72 | 83 |

Pull requests restore but do not save caches; the cold and incremental runs
saved them only so that later runs could be measured. Main also spends about
a second aging restored entries before the checks. Runner speed still
varies: `internal/registration`, the longest package, took 115 to 209
seconds in the 16 runs before and 102 to 208 seconds in the runs above.

A change to a package that Registration, Filing and Accounting all import
still rebuilds them and everything that imports them, so its run costs about
as much as a cold one. 20 of the last 60 merges to main, all made on
27 December 2026, changed `internal/countrypack`, `internal/domain`,
`internal/store` or another such package. The largest remaining cost is
the test databases. Registration, Filing and Accounting alone create and
drop about 2,400 clones per run, and each clone copies 1,083 files for the
registry template or 1,864 for the template with every module. Creating
and dropping one registry clone costs the database about 50 milliseconds of
CPU, about a quarter of its CPU time in a local Registration run, while the
checkpoints those statements force cost little. Cutting that needs fewer
clones or fewer relations per template, which changes tests or the schema.

## Release 4 recovery (P0b)

On 27 December 2026 the ten latest successful runs on `main` took 348, 414,
448, 485, 487, 489, 516, 523, 525 and 545 seconds, a median of 488 and over
the trip wire of 480 below. The two runs after the suite speed work in
[#585](https://github.com/mtjikuzu/civiclevy/pull/585) took 545 and 525.

| Step (seconds) | Median of ten | Range |
| --- | ---: | ---: |
| Full job | 488 | 348 to 545 |
| `go vet` | 32 | 10 to 62 |
| golangci-lint | 64 | 20 to 71 |
| `go test` | 241 | 176 to 303 |
| SonarQube Cloud scan | 121 | 101 to 146 |

**Where the time goes.** The four-CPU runner is the limit, and the same
commit runs for very different times on it. The runner CPU model is the
largest source of the spread: the `go test` step took 164 seconds on an Intel
Xeon 6975P runner, 224 to 237 on Xeon 8573C runners and 283 to 319 on AMD EPYC
7763 runners in the runs below, for the same code. On an EPYC runner the full suite used about 800 CPU
seconds in PostgreSQL and 210 in Go. In the `internal/registration` package,
which starts last and then runs alone for 90 to 140 seconds, a per-process sample
of the database server showed 152 of 255 CPU seconds in the backends that
serve tests (594,000 statements, about 110,000 of them audit-chain appends),
72 in the backends that run `CREATE DATABASE` and `DROP DATABASE` for 1,416
clones, and 11 in the checkpointer. A test that only creates a registry
clone, runs one transaction and drops it costs the server 46 milliseconds of
CPU. Cutting more of that needs fewer clones, fewer relations per template or
cheaper audit appends, which change tests, the schema or production SQL.

**What changed.** Nothing was skipped, retried or moved to another job.
`go vet` and golangci-lint now start in the background after the tests and
coverage check, run while the SonarQube Cloud scan runs, and a later step
fails the job if either failed. The scan waits on downloads, its report
upload and the quality gate, so it does not use all four CPUs all the time,
and the two checks use what it leaves. `go build` runs while the
database image pulls, and the keyboard journey driver installs in the
background. The summary now records the runner CPU model.

**What did not help**, measured so that nobody repeats it:

- Starting the longest packages first (`registration`, `filing`,
  `accounting`, `test/e2e`) left the step at 283 seconds against 282. The
  runner is saturated for the whole step, so the order does not matter.
- `-parallel` of 2, 3 and 4 against 8, run one after another on the full
  suite on one EPYC runner, took 311, 288 and 284 seconds against 279 and 319
  for 8. The lowest value cut database CPU by 8% and none shortened the wall
  time. On the registration package alone, total CPU fell 12% to 24% from 8
  to 4, with the same or a longer wall time.
- PostgreSQL settings: `io_method=sync`, `wal_level=minimal`, 32 MB and 1 GB
  `shared_buffers`, `track_counts=off`, an unconfined seccomp profile.
  Each left the roughly 295 CPU seconds of the registration run within 5%.
- `STRATEGY = WAL_LOG` for clones costs more than twice the CPU of
  `FILE_COPY`.
- Running vet and lint at the lowest priority during the tests, instead of
  after them, slowed the test step from 224 to 366 seconds on the same
  runner model.
- `GOGC=400` cut golangci-lint's CPU by 45% but raised its peak memory from
  4.5 to 10 GB, too much beside the database and the scan. It cut the Go
  CPU of a registration test run by only 7%.

**Measured after the change**, on pull request
[#592](https://github.com/mtjikuzu/civiclevy/pull/592). Pull requests restore
but never save caches and skip the cache trim, so a run on `main` takes
roughly eight to ten seconds longer than the same run here.

| Run | Runner CPU | Change in the commit | Full job | `go test` | Scan |
| --- | --- | --- | ---: | ---: | ---: |
| [1](https://github.com/mtjikuzu/civiclevy/actions/runs/52177695071/attempts/1) | AMD EPYC 7763 | workflow only | 409 | 286 | 93 |
| [2](https://github.com/mtjikuzu/civiclevy/actions/runs/52177695071/attempts/2) | AMD EPYC 7763 | workflow only | 404 | 283 | 84 |
| [3](https://github.com/mtjikuzu/civiclevy/actions/runs/52181129511/attempts/1) | Intel Xeon 8573C | `internal/countrypack` API | 383 | 224 | 123 |
| [4](https://github.com/mtjikuzu/civiclevy/actions/runs/52181129511/attempts/2) | AMD EPYC 7763 | `internal/countrypack` API | 504 | 319 | 149 |
| [5](https://github.com/mtjikuzu/civiclevy/actions/runs/52184147888/attempts/1) | AMD EPYC 7763 | merged `main` | 460 | 304 | 120 |
| [6](https://github.com/mtjikuzu/civiclevy/actions/runs/52184147888/attempts/2) | Intel Xeon 8573C | merged `main` | 355 | 237 | 85 |
| [7](https://github.com/mtjikuzu/civiclevy/actions/runs/52184147888/attempts/3) | Intel Xeon 6975P | merged `main` | 259 | 164 | 66 |

Runs 3 and 4 changed a package that most others import, so vet and lint redid
their work: vet took 23 to 30 seconds and lint 103 to 130 in the background,
and the scan slowed by 40 to 60 seconds while sharing the CPUs. Earlier
revisions of this change, with `go build` also in the background, took 274,
286 and 285 seconds with test steps of 169 to 193 seconds and 396 to 402
seconds with test steps of 282 and 283, all with a warm cache and no code
change.

**Not yet shown.** The test is ten consecutive runs on `main` after this
merges: a median of 430 seconds or less and none at 500. Run 4, a core change
on the slower runner model, took 504 here, so a slow runner and a core change
together can still reach the limit. If the median is above 430 or any run
reaches 500, the next recovery has to cut database work in tests, as above.

## Release 4 database recovery

The P0b gate was missed: the six main runs after it merged took 440, 591,
340, 353, 434 and 357 seconds. The
[591-second run](https://github.com/mtjikuzu/civiclevy/actions/runs/52188576476/job/161382653321)
ran on an AMD EPYC 7763 runner with `go test` at 330 seconds and the
SonarQube Cloud scan at 203 seconds. Its slowest packages were:

| Package | Seconds |
| --- | ---: |
| `internal/registration` | 201 |
| `internal/filing` | 111 |
| `test/e2e` | 81 |
| `internal/accounting` | 79 |
| `internal/wiring` | 34 |
| `internal/store` | 28 |
| `internal/store/storetest` | 22 |
| `internal/filing/paper` | 20 |

The 203-second scan did not overlap `go test`: the test step finished at
23:38:12 and the scan started at 23:38:13. It shared the runner with the
background `go vet` (33 seconds) and `golangci-lint` (139 seconds), which is
why the scan analysis took 3:00 against 85 to 99 seconds when it ran alone.
Serialising the scan and those checks would add their CPU time instead of
hiding it in the scan's network waits, so their order is unchanged.

**Where the database work went.** Locally under
`flock /tmp/civiclevy-fullsuite.lock`, after pinning PostgreSQL and Go to four
CPUs, a registration run spent about 313 CPU seconds in PostgreSQL. Of that,
about 140 seconds went to 1,422 template clones and drops (about 105
milliseconds of server CPU per clone and drop under four admin slots), while
the rest was query work. The largest repeated queries were 110,232 audit
chain appends (15 seconds of execution), 36,880 mutation audit inserts (14
seconds before batching), 35,558 profile change inserts (5.8 seconds) and
36,666 history inserts (3.5 seconds). A module template with every migration
copied 1,862 files and cost 113 milliseconds per clone and drop on the same
machine, against 67 milliseconds for the registry template. The same pattern
held in filing and accounting: clone and drop cost most of their server CPU,
and the same per-test writes repeated across packages.

**What changed.**

- Templates are scoped to the schemas a package uses: registry only, Filing
  only, Accounting only, or all modules. Module templates start from a clone
  of the sealed registry template, so the registry migrations run once. The
  template compacts its relations, omits performance-only non-unique indexes
  and resets planner estimates so tests still see the same schema and
  uniqueness rules. Compaction reduced the registry template from 17 MB to
  14 MB and the all-module template from 26 MB to 22 MB.
- `FreshModuleURL` clones the sealed registry template and applies only the
  requested module migrations instead of replaying the registry migrations in
  each migration package.
- Migration 00207 collapses each deferred audit chain append into one
  statement and encodes the payload in the trigger. Chain order and digest
  bytes are unchanged; a 5,000-row commit benchmark fell from 559 to 850
  milliseconds to 463 to 526 milliseconds.
- Mutation audit rows, profile effective changes, chart rows and staged
  schedule upload rows use multi-row statements instead of one round trip per
  row. Accounting core grants are sealed into the template, so each test
  clone no longer reruns the grant block.
- Store tests that do not exercise migrations use the migrated template, and
  core packages that only use registry and core tables use the smaller
  registry template.

**Measured after.** On pull request
[#615](https://github.com/mtjikuzu/civiclevy/pull/615), final code commit
`5c85b9a4`, the build job took 408 seconds on an AMD EPYC 9V74 runner and
489 seconds on an AMD EPYC 7763 runner:

| Run | Runner CPU | Full job | `go test` | Scan |
| --- | --- | ---: | ---: | ---: |
| [Before, main](https://github.com/mtjikuzu/civiclevy/actions/runs/52188576476/job/161382653321) | AMD EPYC 7763 | 591 | 330 | 203 |
| [After, PR #615](https://github.com/mtjikuzu/civiclevy/actions/runs/52224616600/job/161498245404) | AMD EPYC 9V74 | 408 | 236 | 124 |
| [After, PR #615](https://github.com/mtjikuzu/civiclevy/actions/runs/52225788520/job/161501981344) | AMD EPYC 7763 | 489 | 297 | 154 |

The slowest packages on the after run were `internal/registration` at 143.9
seconds, `internal/filing` at 67.6, `test/e2e` at 61.1,
`internal/accounting` at 56.6, `internal/wiring` at 20.5,
`internal/store/storetest` at 17.9, `internal/store` at 16.1 and
`internal/filing/paper` at 14.4. No check, test or coverage gate was removed.

## Release 4 second CI recovery

On 28 December 2026 the build job's two largest remaining steps were the
SonarQube Cloud scan and `go test`. On the slowest recent main run, the
528-second job on an Intel Xeon 8370C runner, `go test` took 270 seconds and
the scan 201. The scan spent 86 seconds in the Go sensor on 1,989 Go files
across the 66 packages (903 product files and 1,098 test files), 12 in the Go
security sensor, 9 in the JavaScript/CSS sensor, 3 in the PL/SQL sensor and
about 50 in report processing and the quality gate. Scanner CLI download,
JRE provisioning, analyzer plugin downloads and loading took roughly 19
seconds on every fresh runner; the workflow cached none of them. There are no
generated Go files, vendored trees or large fixture directories to exclude,
and no Sonar exclusion or rule changed.

The slow test packages were driven by per-test setup. Each test server called
`countrypack.Default`, which decoded, validated and compiled the embedded
reference pack from scratch. Go CPU profiles measured that work as 6.3 of
49.3 seconds in Registration, 3.2 of 13.1 in Filing, 2.2 of 12.5 in
Accounting and 0.8 of 17.6 in the e2e package. A test-only helper now caches
the parsed template and deep-copies it for each caller, so tests that mutate
their pack stay isolated and the clock gates still run. Production loading is
unchanged.

The Sonar scanner CLI and `~/.sonar` are restored from the newest main run;
the nightly main analysis and manual runs save them, while main pushes skip the
scan and this cache. The scanner cache restore takes 7 to 9 seconds and
saves about 11 seconds of scan work on a paired EPYC 7763 comparison (158 to
147 seconds).

| Run | Runner CPU | Full job | `go test` | Scan |
| --- | --- | ---: | ---: | ---: |
| [Before, main](https://github.com/mtjikuzu/civiclevy/actions/runs/52240044138) | AMD EPYC 9V74 | 457 | 238 | 171 |
| [Before, main](https://github.com/mtjikuzu/civiclevy/actions/runs/52229447108) | AMD EPYC 9V74 | 461 | 244 | 171 |
| [After, PR #626 attempt 1](https://github.com/mtjikuzu/civiclevy/actions/runs/52279591003/attempts/1) | AMD EPYC 9V74 | 305 | 191 | 68 |
| [After, PR #626 attempt 2](https://github.com/mtjikuzu/civiclevy/actions/runs/52279591003/attempts/2) | Intel Xeon 6975P-C | 259 | 151 | 64 |

Both after runs restored the PR's own warm build, lint and Sonar caches, so
they measure the steady state; a main run after merge starts with the previous
main caches. No test, assertion, check or coverage threshold was removed.

## Test budget

Release 3 had to bring `go test` to **230 seconds or less before adding any
ledger tests** and could add at most **45 seconds**, for a ceiling of 275.

| Release 3 tests | Additional seconds |
| --- | ---: |
| Pure and guard | 5 |
| Handler and event | 8 |
| Database and job | 15 |
| Journeys | 17 |

### Release 4

Release 4 may add at most **40 seconds** to the `go test` step, measured from
the base in the table of runs above: 164 to 237 seconds on Intel runners and
283 to 319 on AMD EPYC runners, at 259 to 504 seconds for the full job.

| Release 4 tests | Additional seconds |
| --- | ---: |
| Pure and guard | 5 |
| Handler and event | 7 |
| Database and job | 13 |
| Journeys | 15 |

Each Payments pull request states in its description the seconds it adds to
`go test` and the family each belongs to. Take them from the `ci-times`
artifact of the pull request run and the latest `main` run, on the same runner
CPU model, which the job summary now records.

Record the job duration and the change in test time in each pull request that
adds tests. The job summary and the `ci-times.json` file in the `ci-times`
artifact list the steps through database cleanup and the ten slowest Go
packages. Packages can run concurrently, so their times do not add up to
the test step's wall time. The vet and lint checks run beside the scan on runs
that have one, so their time shows in the scan step and the `Wait for go vet and
golangci-lint` step rather than in steps of their own. The full job time also
includes reporting and post-job cleanup.

## Trip wires

- Start recovery work before the next ledger item merges if the median
  job time of the last ten successful runs on `main` reaches **480 seconds**
  or any job reaches **540 seconds**.
- Investigate immediately if any job reaches **570 seconds** or times out.
