package config

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
)

// loadStage is a part of a load, as a reload that panics in it reports it.
type loadStage struct {
	// doing is what the load does in the stage, as it reads after "panicked
	// while".
	doing string
	// category is the sentinel an error from the stage carries. SetDefaults
	// and a decode hook return no error of their own: a panic in either
	// takes the category of the decoding it is part of.
	category error
}

//nolint:gochecknoglobals // immutable stages
var (
	optionsStage        = loadStage{doing: "reading options", category: ErrOption}
	schemaStage         = loadStage{doing: "checking the schema", category: ErrSchema}
	defaultsStage       = loadStage{doing: "setting defaults", category: ErrValidation}
	sourcesStage        = loadStage{doing: "reading sources", category: ErrSource}
	entriesStage        = loadStage{doing: "judging entries", category: ErrValidation}
	mergeStage          = loadStage{doing: "merging sources", category: ErrValidation}
	invalidEntriesStage = loadStage{doing: "reporting invalid entries", category: ErrSource}
	shadowedStage       = loadStage{doing: "reporting shadowed inputs", category: ErrValidation}
	decodeStage         = loadStage{doing: "decoding", category: ErrValidation}
	unknownStage        = loadStage{doing: "checking for unknown keys", category: ErrValidation}
	secretsStage        = loadStage{doing: "populating secrets", category: ErrSecretProvider}
	validateStage       = loadStage{doing: "validating", category: ErrValidation}
	provenanceStage     = loadStage{doing: "recording provenance", category: ErrSchema}
	compareStage        = loadStage{doing: "comparing with the last load", category: ErrValidation}
)

// postLoadStage is the stage of the post-load hook at position i.
func postLoadStage(i int) loadStage {
	stage := loadStage{doing: "running hook " + strconv.Itoa(i), category: ErrPostLoad}
	return stage
}

// progress is the stage a load is in, kept for a load that recovers a panic.
// It is nil for a first load, whose panic nothing recovers. Only the load's
// own goroutine moves it.
type progress struct {
	stage loadStage
}

func (p *progress) enter(stage loadStage) {
	if p == nil {
		return
	}
	p.stage = stage
}

// reload is load after prev, for a process that is serving prev's config: a
// panic anywhere in it, in the caller's hooks and handlers or in this
// package's own code, fails the load with the category of the stage it was
// in rather than ending the process. The stack goes to the loader's logger.
// What the load panicked with goes nowhere: a hook that panics over a value
// it was handed may quote it, and the error reaches every log.
func (l *Loader[T]) reload(ctx context.Context, prev *Loaded[T]) (loaded *Loaded[T], err error) {
	at := &progress{stage: optionsStage}
	defer func() {
		panicked := recover()
		if panicked == nil {
			return
		}
		stack := debug.Stack()
		logger := l.logger
		if logger == nil {
			logger = slog.New(slog.DiscardHandler)
		}
		logger.ErrorContext(ctx, "config reload panicked", slog.String("stage", at.stage.doing), slog.String("stack", string(stack)))
		loaded = nil
		err = fmt.Errorf("%w: panicked while %s", at.stage.category, at.stage.doing)
	}()
	loaded, err = l.load(ctx, prev, at)
	return loaded, err
}
