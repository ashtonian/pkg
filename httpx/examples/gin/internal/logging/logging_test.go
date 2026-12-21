//go:build unit

package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestLoggerWritesJSONWithTraceAndRequestID(t *testing.T) {
	var out bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(LevelTrace)
	logger := New(&out, level)
	ctx := WithRequestID(context.Background(), "req-1")

	logger.Log(ctx, LevelTrace, "health check")

	var entry map[string]any
	err := json.Unmarshal(out.Bytes(), &entry)
	if err != nil {
		t.Fatalf("decoding %q: %v", out.String(), err)
	}
	if entry["level"] != "TRACE" || entry["request_id"] != "req-1" || entry["msg"] != "health check" {
		t.Fatalf("unexpected entry: %v", entry)
	}
}

func TestLevelGateAndStartupEntry(t *testing.T) {
	var out bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelWarn)
	logger := New(&out, level)

	logger.Info("dropped at the default level")
	err := Starting(context.Background(), logger, "example", slog.LevelWarn, slog.String("addr", "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}

	var entry map[string]any
	err = json.Unmarshal(out.Bytes(), &entry)
	if err != nil {
		t.Fatalf("want exactly the startup entry, got %q: %v", out.String(), err)
	}
	if entry["msg"] != "starting" || entry["level"] != "INFO" || entry["log_level"] != "WARN" || entry["addr"] != "127.0.0.1:0" {
		t.Fatalf("unexpected startup entry: %v", entry)
	}
}

func TestParseLevel(t *testing.T) {
	for _, tt := range []struct {
		name    string
		text    string
		want    slog.Level
		wantErr bool
	}{
		{name: "trace", text: "TRACE", want: LevelTrace},
		{name: "debug", text: "debug", want: slog.LevelDebug},
		{name: "warn", text: "warn", want: slog.LevelWarn},
		{name: "unknown", text: "verbose", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseLevel(tt.text)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("ParseLevel(%q) = %v, %v", tt.text, got, err)
			}
		})
	}
}
