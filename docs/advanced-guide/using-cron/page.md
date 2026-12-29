---
description: "Schedule recurring tasks in GoFr with the built-in cron runner. Register handlers on cron expressions to automate cleanup, syncs, and periodic background work."
nextjs:
  metadata:
    title: "Cron Jobs in GoFr — Scheduled Tasks Inside Your Service"
    description: "Schedule recurring tasks in GoFr with the built-in cron runner. Register handlers on cron expressions to automate cleanup, syncs, and periodic background work."
---

# Cron job scheduling

Cron is a task scheduler that allows user to automate commands or scripts to 
run at specific times, dates, or intervals. This makes cron a powerful tool for system administrators and developers who 
want to automate repetitive tasks.

What can users automate with cron?

- **System maintenance**: Cron can be used to schedule regular backups, update software packages, or clean up temporary files.
- **Data processing**: Users can use cron to download data from the internet at specific times, process it, and generate reports.
- **Sending notifications**: Cron can be used to trigger emails or other notifications based on events or system logs.

Basically, any task that can be expressed as a command or script can be automated with cron.

Writing a cron job!
On Linux like systems cron jobs can be added by adding a line to the crontab file, specifying the schedule and the command
that needs to be run at that schedule. The cron schedule is expressed in the following format:

`minute hour day_of_month month day_of_week`

GoFr also allows an optional field for `second` as first part in the schedule format, like in the following format:

`second minute hour day_of_month month day_of_week`

Each field can take a specific value or combination of values to define the schedule. Users can use special characters like 
`*` (asterisk) to represent **any** value and `,` (comma) to separate multiple values. It also supports `0-n` to define a
range of values for which the cron should run and `*/n` to define number of times the cron should run. Here n is an integer.

The `n` in `*/n` is a step and must be greater than 0, and the start of a range must not be greater than its end, so
`*/0` and `10-5` are rejected: `AddCronJob` logs the error and does not add the job. A step can also follow a range, as in
`10-30/5`, and can be mixed with other values in a comma separated list, for example `*/30,45` in the minute field runs at
minutes 0, 30 and 45. A comma separated list must not have an empty value, so `*/30,`, `5,,6` and `,5` are
rejected in the same way. A step must not be followed by other characters either, so `*/5abc` and `1-10/2abc` are
rejected too.

## Adding cron jobs in GoFr applications
Adding cron jobs to GoFr applications is made easy with a simple injection of user's function to the cron table maintained
by the GoFr. With the 5-field format the minimum time difference between a cron job's two consecutive runs is a minute,
since minute is then the least significant scheduling parameter — the job fires once per minute, at second 0. Adding the
optional leading `second` field lowers that to a second, as GoFr's scheduler evaluates every registered schedule once per
second.

Cron job with generic format:
```go
app.AddCronJob("* * * * *", "job-name", func(ctx *gofr.Context) {
	// the cron job that needs to be executed at every minute
})
```
Cron job with optional second in format: 
```go
app.AddCronJob("* * * * * *", "job-name", func(ctx *gofr.Context) {
    // the cron job that needs to be executed at every second
})
```
The `AddCronJob` methods takes three arguments—a cron schedule, the cron job name(for tracing) and the set of statements 
that are to be executed at the given schedule.

### Example

```go
package main

import (
	"time"

	"gofr.dev/pkg/gofr"
)

func main() {
	app := gofr.New()

	// Run the cron job every 5 hours(*/5), at minute 0
	app.AddCronJob("0 */5 * * *", "", func(ctx *gofr.Context) {
		ctx.Logger.Infof("current time is %v", time.Now())
	})

	// Run the cron job every 10 seconds(*/10)
	app.AddCronJob("*/10 * * * * *", "", func(ctx *gofr.Context) {
		ctx.Logger.Infof("current time is %v", time.Now())
	})

	app.Run()
}
```

### Reporting failure

A job registered with `AddCronJob` cannot report failure: every run that does
not panic counts as a success. Register with `AddCronJobWithError` instead and
return an error; GoFr logs it and counts the run in `app_cron_job_failures`.

```go
app.AddCronJobWithError("0 2 * * *", "nightly-sync", func(ctx *gofr.Context) error {
	return syncOrders(ctx)
})
```

### Cron job metrics

GoFr automatically collects metrics for all registered cron jobs. These metrics are available on the `/metrics` endpoint (default port 2121) and include:

- `app_cron_job_total`: Total number of times a cron job has been triggered.
- `app_cron_job_success`: Number of successful executions.
- `app_cron_job_failures`: Number of failed executions (panics, and errors returned by jobs registered with `AddCronJobWithError`).
- `app_cron_job_duration`: Duration of execution in **seconds**.

Each metric is labeled with the `job` (user-defined name) to allow fine-grained filtering and monitoring.

### Shutdown and cancellation

Each run of a cron job gets its own `*gofr.Context`. That context is canceled as soon as the application
begins shutting down (or when the scheduler is stopped), so `ctx.Done()` fires and `ctx.Err()` returns
`context.Canceled`. No new runs start after that point.

The application then waits for the jobs that are still running, but only until `SHUTDOWN_GRACE_PERIOD`
(default `30s`) expires. A job still running after that is left behind, and shutdown carries on without it.

To stop promptly, a long-running job should check `ctx.Done()` between units of work and pass `ctx` to
datasource and HTTP calls, so those return early too:

```go
app.AddCronJob("*/5 * * * *", "sync-orders", func(ctx *gofr.Context) {
	for _, id := range pendingOrderIDs(ctx) {
		select {
		case <-ctx.Done():
			ctx.Logger.Infof("sync-orders stopped early: %v", ctx.Err())
			return
		default:
		}

		syncOrder(ctx, id)
	}
})
```

Logs written through `ctx.Logger` during a run carry the trace ID of that run's span.

> #### Check out the example on how to add cron jobs in GoFr: [Visit GitHub](https://github.com/gofr-dev/gofr/blob/main/examples/using-cron-jobs/main.go)
