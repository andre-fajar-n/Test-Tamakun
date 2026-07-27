# Test-Tamakun — Bulk Email Campaign Sender

A Go CLI that sends a single promotional email campaign — same subject/body, personalized per recipient — to a large CSV list of customers as fast as reasonably possible, with crash-safe resume, deduplication, rate limiting, retries, and observability.

Full requirements/spec: [`.omc/specs/deep-interview-bulk-email-campaign.md`](.omc/specs/deep-interview-bulk-email-campaign.md). Design + correctness rationale: [`.omc/plans/bulk-email-campaign-plan.md`](.omc/plans/bulk-email-campaign-plan.md).

## What this is (and isn't)

- Ships an `EmailProvider` interface with a **mock implementation only** (`internal/provider/mock`) — configurable simulated latency and failure rate. No real vendor (SES/SendGrid/etc.) is wired up. Swapping in a real provider requires implementing `EmailProvider` and changing one line in `cmd/send/main.go`; the pipeline never references the mock directly.
- Is a one-shot CLI, not a server. Resume works by re-running the same command against the same checkpoint database.
- Has no fixed performance SLA. Speed is demonstrated by actually running the benchmark below and reading the printed metrics — see [Benchmark](#benchmark).

## Build

```sh
go build ./...
```

## Usage

```sh
go run ./cmd/send \
  --csv customers.csv \
  --campaign campaign.example.yaml \
  --state-db state.db \
  --workers 50 \
  --rate-per-sec 100 \
  --max-retries 5 \
  --failed-report failed.csv
```

Flags (all optional except `--csv`/`--campaign`):

| Flag | Default | Meaning |
|---|---|---|
| `--csv` | *(required)* | Path to the recipient CSV, two columns: `name,email` |
| `--campaign` | *(required)* | Path to a YAML campaign config (see below) |
| `--state-db` | `state.db` | bbolt checkpoint database — resume state and dedup history live here |
| `--workers` | `50` | Concurrent send workers |
| `--rate-per-sec` | `100` | Shared send rate limit across all workers |
| `--max-retries` | `5` | Total attempts per recipient, including the first |
| `--seed` | `42` | RNG seed for the mock provider (reproducible benchmark runs) |
| `--latency` | `10ms` | Simulated per-send latency of the mock provider |
| `--failure-rate` | `0.05` | Simulated failure probability of the mock provider (0–1) |
| `--failed-report` | `failed.csv` | Where the exhausted-failure report is written |

### Campaign config format

```yaml
title: Summer Sale Announcement
body: |
  Hi {{.Name}}, check out our summer sale!
```

`body` is a Go `text/template` string executed once per recipient with `{.Name, .Email}` in scope. It's validated (parsed **and** dry-run rendered) at startup — a template referencing an undefined field fails the run immediately, before any email is sent.

### Resume

Re-running the exact same command (same `--csv` and, critically, same `--state-db`) resumes: every recipient already recorded as `sent` is skipped. There is no separate "resume" flag or mode — resume is just what happens when you point at an existing checkpoint database.

**Correctness boundary:** each recipient's checkpoint (`sent`/`failed`) is written synchronously, immediately after the provider call returns, before the next recipient is picked up. A crash can only produce a duplicate send in the sub-millisecond gap between the provider call succeeding and that write committing — bounded by at most `--workers` in-flight sends at the exact instant of a crash, not the whole in-flight backlog. This is an inherent limit of at-least-once delivery without provider-side idempotency keys (which no real email API generally offers), not a gap that was overlooked — see the plan's "Correctness Argument" section for the full reasoning and the design alternatives that were rejected.

A crash that happens *before* the provider call succeeds simply leaves that recipient unrecorded, and it's retried on the next run — that's normal, not a bug.

### Metrics & logs

Structured JSON logs go to **stderr** (so stdout stays clean for the final summary line). A progress line is logged every 5 seconds while a run is in flight, and a final summary is printed to stdout on completion:

```
total=1000000 success=947523 fail=49978 invalid=1247 duplicate=1252 elapsed=3m12.4s throughput=5181.34/s
```

### Failed-report

`--failed-report` (default `failed.csv`) lists every recipient whose retries were exhausted, with the recipient's email, name, attempt count, last error, and timestamp — enough detail to drive a manual or automated retry pass later.

## Generating benchmark data

```sh
go run ./cmd/gen-customers --count 1000000 --out customers_1m.csv
```

Add `--with-noise` to inject a small percentage of intentionally invalid and duplicate rows, useful for exercising the filter/dedup paths at scale:

```sh
go run ./cmd/gen-customers --count 1000000 --out customers_1m_noisy.csv --with-noise
```

## Benchmark

There's no fixed pass/fail throughput target — the benchmark run itself, plus the metrics summary it prints, is the evidence of "as fast as reasonably possible":

```sh
go run ./cmd/gen-customers --count 1000000 --out customers_1m.csv
go run ./cmd/send --csv customers_1m.csv --campaign campaign.example.yaml \
  --state-db bench.db --workers 200 --rate-per-sec 5000 --failed-report bench-failed.csv
```

Tune `--workers` and `--rate-per-sec` for your machine; the mock provider's `--latency` dominates per-email wall time, so throughput scales roughly with `workers / latency`, capped by `--rate-per-sec`.

### Verifying crash-resume manually

```sh
go run ./cmd/send --csv customers_1m.csv --campaign campaign.example.yaml --state-db bench.db &
PID=$!; sleep 2; kill -9 $PID   # simulate a hard crash mid-run

go run ./cmd/send --csv customers_1m.csv --campaign campaign.example.yaml --state-db bench.db
# resumes; already-sent recipients from before the kill are skipped
```

## Testing

```sh
go test ./... -race
```

Notable tests:
- `internal/store/checkpoint_test.go` — concurrent `SetSent` calls from many goroutines, verifying bbolt safely serializes writes without external coordination (the core assumption the whole resume design rests on).
- `internal/pipeline/pipeline_test.go` — `TestRunResumesAfterSIGKILLWithoutDuplicates` simulates a genuine non-cooperative abandonment mid-run (not a graceful context-cancel) and asserts, via the mock provider's call counter, that a second run against the same checkpoint database sends every unique valid recipient exactly once.

## Project layout

```
cmd/send/            CLI entrypoint
cmd/gen-customers/    synthetic benchmark data generator
internal/model/        Customer type
internal/csvstream/    streaming CSV reader (bounded memory regardless of row count)
internal/validate/      email syntax validation + normalization
internal/campaign/      campaign config loading + template validate/render
internal/provider/      EmailProvider interface
internal/provider/mock/ mock EmailProvider implementation
internal/ratelimit/     shared rate limiter
internal/retry/         exponential backoff with jitter
internal/store/         bbolt-backed checkpoint store (resume + dedup + failed-report)
internal/metrics/       counters, throughput reporter, final summary
internal/pipeline/      orchestrator wiring everything together
internal/logging/       structured logger setup
```
