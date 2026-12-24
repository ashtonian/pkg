package main

import (
	"context"
	"fmt"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"
)

// AppConfig is the schema: Kong makes --port and --log-level of it.
type AppConfig struct {
	Port     int    `koanf:"port" config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
	LogLevel string `koanf:"log_level" config:"log_level" default:"info" validate:"oneof=debug info warn error" desc:"Log level"`
}

type CLI struct {
	Config    string `type:"path" default:"config.yaml" help:"Config file."`
	AppConfig `embed:""`
}

func main() {
	var cli CLI
	files := func(*kong.Context) ([]config.Option, error) {
		files := []config.Option{config.WithFile(cli.Config)}
		return files, nil
	}
	kong.Parse(&cli, kongprovider.Load(context.Background(), &cli.AppConfig, []string{"APP"}, files))
	fmt.Printf("port %d, log level %s\n", cli.Port, cli.LogLevel)
}
