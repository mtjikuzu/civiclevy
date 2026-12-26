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
