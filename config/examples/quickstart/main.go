package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

type DBConfig struct {
	Host     string `config:"host" default:"localhost" desc:"Database host"`
	MaxConns int    `config:"max_conns" default:"25" validate:"min=1" desc:"Connection pool size"`
	Password string `config:"password" validate:"required" desc:"Database password"`
}

type AppConfig struct {
	Port     int           `config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
	Timeout  time.Duration `config:"timeout" default:"30s" desc:"Request timeout"`
	LogLevel slog.Level    `config:"log_level" default:"info" desc:"Lowest level logged"`
	DB       DBConfig      `config:"db"`
}

func main() {
	logLevel := new(slog.LevelVar) // info until the config sets it
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))
	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithFile("config.yaml"), // optional: skipped when absent
		config.WithEnvPrefix("APP"),    // APP_PORT, APP_DB_MAX_CONNS, APP_DB_PASSWORD, ...
		config.WithLogger(logger),      // a load given no logger logs nothing
	)
	if err != nil {
		logger.Error("loading config", slog.Any("error", err)) // names the failing key, never a secret's value
		os.Exit(1)
	}
	logLevel.Set(cfg.LogLevel)
	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stderr))
	if err != nil {
		logger.Error("printing config", slog.Any("error", err))
		os.Exit(1)
	}
}
