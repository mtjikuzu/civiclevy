# CI time budget

CI runs every check in one job with a 10-minute limit. Use the job's start
and finish times in GitHub Actions to measure the total, excluding queue time.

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

## Test budget

Bring `go test` to **230 seconds or less before adding any ledger tests**.
Release 3 may add at most **45 seconds** to that step, for a ceiling of
275 seconds.

| Release 3 tests | Additional seconds |
| --- | ---: |
| Pure and guard | 5 |
| Handler and event | 8 |
| Database and job | 15 |
| Journeys | 17 |

Record the job duration and the change in test time in each ledger pull
request. The job summary and the `ci-times.json` file in the `ci-times`
artifact list the steps through database cleanup and the ten slowest Go
packages. Packages can run concurrently, so their times do not add up to
the test step's wall time. The full job time also includes reporting and
post-job cleanup.

## Trip wires

- Start recovery work before the next ledger item merges if the median
  job time of the last ten successful runs on `main` reaches **480 seconds**
  or any job reaches **540 seconds**.
- Investigate immediately if any job reaches **570 seconds** or times out.
