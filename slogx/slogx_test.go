package slogx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/slogtest"
)

// entries returns the lines of out, each decoded.
func entries(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var decoded []map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for {
		var entry map[string]any
		err := dec.Decode(&entry)
		if errors.Is(err, io.EOF) {
			return decoded
		}
		if err != nil {
			t.Fatalf("decoding %q: %v", out.String(), err)
		}
		decoded = append(decoded, entry)
	}
}

// line returns what out holds without the time each line begins with.
func line(t *testing.T, out *bytes.Buffer) string {
	t.Helper()
	head, rest, found := strings.Cut(out.String(), `,`)
	isEntry := found && strings.HasPrefix(head, `{"time":`)
	if !isEntry {
		t.Fatalf("want one entry that begins with its time, got %q", out.String())
	}
	text := "{" + strings.TrimSuffix(rest, "\n")
	return text
}

func TestHandlerConforms(t *testing.T) {
	var out bytes.Buffer
	newHandler := func(*testing.T) slog.Handler {
		out.Reset()
		handler := New(&out, new(slog.LevelVar)).Handler()
		return handler
	}
	result := func(t *testing.T) map[string]any {
		entry := entries(t, &out)[0]
		return entry
	}
	slogtest.Run(t, newHandler, result)
}

func TestLevelChangesWhileRunning(t *testing.T) {
	var out bytes.Buffer
	level := new(slog.LevelVar)
	logger := New(&out, level)

	logger.Log(t.Context(), LevelTrace, "dropped at info")
	level.Set(LevelTrace)
	logger.Log(t.Context(), LevelTrace, "health check")
	logger.Debug("cache miss")
	level.Set(slog.LevelError)
	logger.Warn("dropped at error")

	got := entries(t, &out)
	if len(got) != 2 {
		t.Fatalf("want two entries, got %v", got)
	}
	if got[0]["level"] != "TRACE" || got[0]["msg"] != "health check" {
		t.Errorf("trace entry %v", got[0])
	}
	if got[1]["level"] != "DEBUG" {
		t.Errorf("debug entry %v", got[1])
	}
}

func TestNewRefusesNilLevel(t *testing.T) {
	defer func() {
		p := recover()
		if p != "slogx: New needs a level" {
			t.Errorf("recovered %v", p)
		}
	}()
	New(io.Discard, nil)
}

func TestLevelText(t *testing.T) {
	for _, tt := range []struct {
		text string
		want slog.Level
		name string
	}{
		{"trace", LevelTrace, "TRACE"},
		{"Trace", LevelTrace, "TRACE"},
		{"DEBUG-8", LevelTrace, "TRACE"},
		{"debug", slog.LevelDebug, "DEBUG"},
		{"info", slog.LevelInfo, "INFO"},
		{"warn", slog.LevelWarn, "WARN"},
		{"error", slog.LevelError, "ERROR"},
		{"info+2", slog.LevelInfo + 2, "INFO+2"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			var level Level
			err := level.UnmarshalText([]byte(tt.text))
			isRead := err == nil && level.Level() == tt.want
			if !isRead {
				t.Fatalf("read %v, %v", level, err)
			}
			text, err := level.MarshalText()
			if err != nil || string(text) != tt.name {
				t.Errorf("wrote %q, %v, want %q", text, err, tt.name)
			}
		})
	}
}

func TestLevelRefusesOtherNames(t *testing.T) {
	for _, text := range []string{"", "verbose", "trace+1", " trace"} {
		level := Level(slog.LevelWarn)
		err := level.UnmarshalText([]byte(text))
		message := fmt.Sprint(err)
		if !strings.Contains(message, "want trace, debug, info, warn or error") {
			t.Errorf("%q: error %v", text, err)
		}
		if level != Level(slog.LevelWarn) {
			t.Errorf("%q: the level changed to %v", text, level)
		}
	}
}

func TestLevelIsAFlagAndAJSONValue(t *testing.T) {
	var level Level
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.TextVar(&level, "log-level", Level(slog.LevelWarn), "")
	if level != Level(slog.LevelWarn) {
		t.Errorf("default %v", level)
	}
	err := flags.Parse([]string{"-log-level=trace"})
	if err != nil || level != Level(LevelTrace) {
		t.Errorf("flag read as %v, %v", level, err)
	}
	data, err := json.Marshal(level)
	if err != nil || string(data) != `"TRACE"` {
		t.Errorf("JSON %s, %v", data, err)
	}
}

func TestStartingIsWrittenAboveInfo(t *testing.T) {
	for _, tt := range []struct {
		level slog.Level
		name  string
	}{{slog.LevelError, "ERROR"}, {LevelTrace, "TRACE"}} {
		var out bytes.Buffer
		level := new(slog.LevelVar)
		level.Set(tt.level)
		ctx := WithAttrs(t.Context(), slog.String("run_id", "r1"))

		err := Starting(ctx, New(&out, level), level, "orders", "v1.2.3", slog.String("addr", ":8080"))
		if err != nil {
			t.Fatal(err)
		}
		want := `{"level":"INFO","msg":"starting","service":"orders","version":"v1.2.3","log_level":"` + tt.name + `","addr":":8080","run_id":"r1"}`
		got := line(t, &out)
		if got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

type failingWriter struct{}

var errFull = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errFull }

func TestStartingReturnsTheWriteError(t *testing.T) {
	level := new(slog.LevelVar)
	err := Starting(t.Context(), New(failingWriter{}, level), level, "orders", BuildVersion())
	if !errors.Is(err, errFull) {
		t.Errorf("error %v", err)
	}
}

func TestContextAttrs(t *testing.T) {
	request := WithAttrs(context.Background(), slog.String("request_id", "r1"))
	user := WithAttrs(request, slog.Int("user_id", 7))
	replaced := WithAttrs(user, slog.String("request_id", "r2"))
	// A group without a key stands for the attributes in it.
	first := slog.GroupAttrs("", slog.Int("a", 1))
	second := slog.GroupAttrs("", slog.Int("b", 2))
	keyless := WithAttrs(WithAttrs(request, first), second)
	for _, tt := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"none", context.Background(), `"n":1}`},
		{"one", request, `"n":1,"request_id":"r1"}`},
		{"added to", user, `"n":1,"request_id":"r1","user_id":7}`},
		{"replaced", replaced, `"n":1,"request_id":"r2","user_id":7}`},
		{"groups without a key", keyless, `"n":1,"request_id":"r1","a":1,"b":2}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			logger := New(&out, new(slog.LevelVar))
			logger.InfoContext(tt.ctx, "m", slog.Int("n", 1))
			want := `{"level":"INFO","msg":"m",` + tt.want
			got := line(t, &out)
			if got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestContextAttrsStayOutsideGroups(t *testing.T) {
	ctx := WithAttrs(t.Context(), slog.String("request_id", "r1"))
	var out bytes.Buffer
	root := New(&out, new(slog.LevelVar))
	with := root.With(slog.Int("a", 1))
	group := root.WithGroup("g")
	both := with.WithGroup("g").With(slog.Int("b", 2)).With(slog.Int("c", 3)).WithGroup("h").With(slog.Int("d", 4))
	unnamed := slog.New(group.Handler().WithGroup(""))
	for _, tt := range []struct {
		name   string
		logger *slog.Logger
		want   string
	}{
		{"With", with, `"a":1,"n":1,"request_id":"r1"}`},
		{"WithGroup", group, `"g":{"n":1},"request_id":"r1"}`},
		{"With and WithGroup", both, `"a":1,"g":{"b":2,"c":3,"h":{"d":4,"n":1}},"request_id":"r1"}`},
		{"a group without a name", unnamed, `"g":{"n":1},"request_id":"r1"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out.Reset()
			tt.logger.InfoContext(ctx, "m", slog.Int("n", 1))
			want := `{"level":"INFO","msg":"m",` + tt.want
			got := line(t, &out)
			if got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

// Contexts made from the same one must not write into each other's
// attributes.
func TestSiblingContextsAreIndependent(t *testing.T) {
	parent := WithAttrs(t.Context(), slog.String("a", "1"), slog.String("b", "1"))
	first := WithAttrs(parent, slog.String("a", "first"), slog.String("c", "first"))
	second := WithAttrs(parent, slog.String("a", "second"), slog.String("c", "second"))
	for _, tt := range []struct {
		ctx  context.Context
		want string
	}{
		{parent, `"a":"1","b":"1"}`},
		{first, `"a":"first","b":"1","c":"first"}`},
		{second, `"a":"second","b":"1","c":"second"}`},
	} {
		var out bytes.Buffer
		New(&out, new(slog.LevelVar)).InfoContext(tt.ctx, "m")
		want := `{"level":"INFO","msg":"m",` + tt.want
		got := line(t, &out)
		if got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// Nor must loggers: each is made while the one before it is in use, from
// slices that have room left.
func TestSiblingLoggersAreIndependent(t *testing.T) {
	var out bytes.Buffer
	groups := New(&out, new(slog.LevelVar)).WithGroup("g").WithGroup("h").WithGroup("i")
	first := groups.WithGroup("first")
	second := groups.WithGroup("second")
	shared := groups
	for i := range 3 {
		name := fmt.Sprintf("x%d", i)
		shared = shared.With(slog.Int(name, i))
	}
	n := slog.Int("n", 1)
	left := shared.With(slog.String("side", "left"))
	right := shared.With(slog.String("side", "right"))
	for _, tt := range []struct {
		logger *slog.Logger
		want   string
	}{
		{first, `"first":{"n":1}`},
		{second, `"second":{"n":1}`},
		{shared, `"x0":0,"x1":1,"x2":2,"n":1`},
		{left, `"x0":0,"x1":1,"x2":2,"side":"left","n":1`},
		{right, `"x0":0,"x1":1,"x2":2,"side":"right","n":1`},
	} {
		out.Reset()
		tt.logger.Info("m", n)
		want := `{"level":"INFO","msg":"m","g":{"h":{"i":{` + tt.want + `}}}}`
		got := line(t, &out)
		if got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// twice hands one record to its handler two times, as a handler that fans out
// does.
type twice struct{ slog.Handler }

func (h twice) Handle(ctx context.Context, record slog.Record) error {
	// One at a time, so the record's slice has room left.
	for i := range 8 {
		name := fmt.Sprintf("x%d", i)
		record.AddAttrs(slog.Int(name, i))
	}
	err := errors.Join(h.Handler.Handle(ctx, record), h.Handler.Handle(ctx, record))
	return err
}

func TestHandlerLeavesTheRecordAlone(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(twice{New(&out, new(slog.LevelVar)).Handler()})
	ctx := WithAttrs(t.Context(), slog.String("request_id", "r1"))
	logger.InfoContext(ctx, "m")

	first, second, _ := strings.Cut(strings.TrimSuffix(out.String(), "\n"), "\n")
	if first != second || strings.Contains(first, "BUG") {
		t.Errorf("the two entries differ:\n%s\n%s", first, second)
	}
}
