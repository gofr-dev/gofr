package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/internal/untraced"
)

// redisHook is a custom Redis hook for logging queries and their durations.
type redisHook struct {
	config  *Config
	logger  datasource.Logger
	metrics Metrics
}

// QueryLog represents a logged Redis query.
type QueryLog struct {
	Query    string `json:"query"`
	Duration int64  `json:"duration"`
	Args     any    `json:"args,omitempty"`
}

func (ql *QueryLog) PrettyPrint(writer io.Writer) {
	if ql.Query == queryPipeline {
		fmt.Fprintf(writer, "\u001B[38;5;8m%-32s \u001B[38;5;24m%-6s\u001B[0m %8d\u001B[38;5;8mµs\u001B[0m %s\n",
			clean(ql.Query), "REDIS", ql.Duration,
			ql.String()[1:len(ql.String())-1])
	} else {
		fmt.Fprintf(writer, "\u001B[38;5;8m%-32s \u001B[38;5;24m%-6s\u001B[0m %8d\u001B[38;5;8mµs\u001B[0m %v\n",
			clean(ql.Query), "REDIS", ql.Duration, ql.String())
	}
}

func clean(query string) string {
	query = regexp.MustCompile(`\s+`).ReplaceAllString(query, " ")
	query = strings.TrimSpace(query)

	return query
}

func (ql *QueryLog) String() string {
	if ql.Args == nil {
		return ""
	}

	switch args := ql.Args.(type) {
	case []any:
		strArgs := make([]string, len(args))
		for i, arg := range args {
			strArgs[i] = fmt.Sprint(arg)
		}

		return strings.Join(strArgs, " ")
	default:
		return fmt.Sprint(ql.Args)
	}
}

// logQuery logs the Redis query information.
func (r *redisHook) sendOperationStats(start time.Time, query string, args ...any) {
	duration := time.Since(start).Microseconds()

	r.logger.Debug(&QueryLog{
		Query:    query,
		Duration: duration,
		Args:     args,
	})

	r.metrics.RecordHistogram(context.Background(), "app_redis_stats",
		float64(duration), "hostname", r.config.HostName, "type", query)
}

// DialHook implements the redis.DialHook interface.
func (*redisHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

// redisotel's command filter receives only the command. Carry the health
// marker through to it without filtering an application's own INFO or PING.
type healthCommand struct{ redis.Cmder }

// ProcessHook implements the redis.ProcessHook interface.
func (r *redisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		name := cmd.Name()
		if (name == "info" || name == "ping") && untraced.Skipped(ctx) {
			cmd = healthCommand{cmd}
		}

		start := time.Now()
		err := next(ctx, cmd)

		r.sendOperationStats(start, name, logArgs(cmd.Args(), r.config.hideArgs)...)

		return err
	}
}

// ProcessPipelineHook implements the redis.ProcessPipelineHook interface.
// It logs every command it receives: all of a plain pipeline, and for a
// transaction the MULTI and EXEC that go-redis wraps around the commands.
func (r *redisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmds)

		if r.config.hideArgs {
			r.sendOperationStats(start, queryPipeline, maskPipeline(cmds))
		} else {
			r.sendOperationStats(start, queryPipeline, pipelineCmds(cmds))
		}

		return err
	}
}

// pipelineCmds logs each pipelined command with its reply, e.g. "get key: value"
// (a credential command logs only its masked arguments).
// The text is built only when the entry is written, so a Debug entry that the
// logger drops (LOG_LEVEL above DEBUG) costs nothing per command. A redis.Cmder
// has no exported fields, so logging the commands themselves would print each
// one as {} in JSON.
type pipelineCmds []redis.Cmder

// MarshalJSON writes the commands as a JSON array of strings.
func (p pipelineCmds) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.texts())
}

// String writes the commands as fmt prints a []string, e.g. "[get key: value]".
func (p pipelineCmds) String() string {
	return fmt.Sprint(p.texts())
}

func (p pipelineCmds) texts() []string {
	logged := make([]string, len(p))

	for i, cmd := range p {
		if secret := credentialArgs(cmd.Args()); secret != nil {
			// cmd.String() prints every argument and cannot be split safely, so a
			// credential command logs its masked arguments and drops the reply and
			// the error text, which can repeat the arguments back.
			logged[i] = maskedText(cmd.Args(), secret)

			continue
		}

		logged[i] = cmd.String()
	}

	return logged
}

// maskCmdArgs keeps the command name (the first argument) and replaces every
// other argument with a fixed mask, so the count stays visible.
func maskCmdArgs(args []any) []any {
	masked := make([]any, len(args))
	for i := range masked {
		masked[i] = redactedArg
	}

	if len(args) > 0 {
		masked[0] = args[0]
	}

	return masked
}

// maskPipeline renders each pipelined command as its name followed by one mask
// per argument, e.g. "set ***** *****".
func maskPipeline(cmds []redis.Cmder) []string {
	masked := make([]string, len(cmds))

	for i, cmd := range cmds {
		parts := make([]string, len(cmd.Args()))
		for j, arg := range maskCmdArgs(cmd.Args()) {
			parts[j] = fmt.Sprint(arg)
		}

		masked[i] = strings.Join(parts, " ")
	}

	return masked
}
