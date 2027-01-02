package slogx_test

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/ashtonian/pkg/slogx"
)

// dropTime leaves the time out of an example's output.
func dropTime(_ []string, attr slog.Attr) slog.Attr {
	if attr.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return attr
}

func Example() {
	err := logOneRequest(context.Background())
	if err != nil {
		fmt.Println("writing the startup entry:", err)
	}
}

func logOneRequest(ctx context.Context) error {
	level := new(slog.LevelVar)
	level.Set(slog.LevelWarn)
	logger := slogx.New(os.Stdout, level)

	err := slogx.Starting(ctx, logger, level, "orders", slogx.BuildVersion(),
		slog.String("addr", ":8080"),
		slog.Bool("db_password_set", true),
	)
	if err != nil {
		return err
	}

	// Where a request arrives, and wherever a stage learns another id.
	ctx = slogx.WithAttrs(ctx, slog.String("request_id", "7f3a"))

	logger.InfoContext(ctx, "dropped at warn")
	logger.WarnContext(ctx, "payment provider slow", slog.Int("attempt", 2))
	level.Set(slogx.LevelTrace)
	logger.Log(ctx, slogx.LevelTrace, "response body", slog.Int("bytes", 512))
	return nil
}

func ExampleLevel() {
	level := new(slog.LevelVar)

	var flagLevel slogx.Level
	flags := flag.NewFlagSet("orders", flag.ContinueOnError)
	flags.TextVar(&flagLevel, "log-level", slogx.Level(slog.LevelWarn), "trace, debug, info, warn or error")
	err := flags.Parse([]string{"-log-level=trace"})
	if err != nil {
		fmt.Println(err)
		return
	}
	level.Set(flagLevel.Level())
	fmt.Println(flagLevel, level.Level() == slogx.LevelTrace)
	// Output: TRACE true
}

func ExampleNewContextHandler() {
	text := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: dropTime})
	logger := slog.New(slogx.NewContextHandler(text))

	ctx := slogx.WithAttrs(context.Background(), slog.String("job_id", "42"))
	logger.WithGroup("copy").InfoContext(ctx, "file copied", slog.Int("bytes", 512))
	// Output: level=INFO msg="file copied" copy.bytes=512 job_id=42
}
