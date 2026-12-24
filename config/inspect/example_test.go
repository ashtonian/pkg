package inspect_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

// ExamplePrintUsage prints what an operator can set, with the environment
// variable for each key; a sensitive default stays hidden.
func ExamplePrintUsage() {
	type AppConfig struct {
		Port     int           `config:"port" default:"8080" desc:"HTTP listen port"`
		Timeout  time.Duration `config:"timeout" default:"30s" desc:"Request timeout"`
		Name     string        `config:"name" validate:"required" desc:"Service name"`
		Password string        `config:"password" default:"hunter2"`
	}
	err := inspect.PrintUsage[AppConfig]("APP", inspect.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// KEY       ENV           TYPE           DEFAULT     DESCRIPTION
	// port      APP_PORT      int            8080        HTTP listen port
	// timeout   APP_TIMEOUT   time.Duration  30s         Request timeout
	// name      APP_NAME      string         (required)  Service name
	// password  APP_PASSWORD  string         [REDACTED]
}

// ExamplePrintTemplate writes the config file a struct describes: every key
// with its default, its description and the variable that sets it; a key with
// no default, and a secret, are commented out with no value.
func ExamplePrintTemplate() {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost" desc:"Database host"`
		Password string `config:"password" validate:"required"`
	}
	type AppConfig struct {
		Port    int           `config:"port" default:"8080" desc:"HTTP listen port"`
		Timeout time.Duration `config:"timeout" default:"30s"`
		Tags    []string      `config:"tags" default:"web,api"`
		DB      DBConfig      `config:"db"`
	}
	err := inspect.PrintTemplate[AppConfig]("APP", inspect.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// # Configuration for inspect_test.AppConfig: every key with its default. A commented key has
	// # no default, or one that is not shown; uncomment it to set it.
	// # HTTP listen port
	// # int; env APP_PORT
	// port: 8080
	// # time.Duration; env APP_TIMEOUT
	// timeout: 30s
	// # []string; env APP_TAGS
	// tags:
	//   - web
	//   - api
	// db:
	//   # Database host
	//   # string; env APP_DB_HOST
	//   host: localhost
	//   # string, required, sensitive; env APP_DB_PASSWORD
	//   # password:
}

// ExamplePrintExplain shows where each value came from: a tag default, an
// environment variable by name, and a post-load hook that changed a value
// after decoding. The password's value stays redacted; its source does not.
func ExamplePrintExplain() {
	type DB struct {
		Host     string `config:"host" default:"localhost"`
		Password string `config:"password"`
	}
	type AppConfig struct {
		Port     int    `config:"port" default:"8080"`
		LogLevel string `config:"log_level" default:"info"`
		DB       DB     `config:"db"`
	}
	snap, err := config.LoadSnapshot[AppConfig](context.Background(),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_PORT=9000", "APP_DB_PASSWORD=s3cret"}
			return environ
		}),
		config.WithPostLoad(func(_ context.Context, c *AppConfig) error {
			c.LogLevel = strings.ToUpper(c.LogLevel)
			return nil
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// KEY          VALUE       SOURCE
	// ---------------------------------------------------
	// port         9000        environment APP_PORT
	// log_level    INFO        tag_default → post_load 0
	// db.host      localhost   tag_default
	// db.password  [REDACTED]  environment APP_DB_PASSWORD
}

// ExamplePrintRedacted prints the effective config as JSON with each field's
// description, the password withheld.
func ExamplePrintRedacted() {
	type AppConfig struct {
		Port     int    `config:"port" desc:"HTTP port"`
		Password string `config:"password" desc:"Database password"`
	}
	cfg := &AppConfig{Port: 8080, Password: "s3cr3t"}
	err := inspect.PrintRedacted(cfg,
		inspect.WithFormat(inspect.FormatJSON),
		inspect.WithIncludeDescriptions(),
		inspect.WithWriter(os.Stdout),
	)
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// {
	//   "password": {
	//     "value": "[REDACTED]",
	//     "type": "string",
	//     "description": "Database password"
	//   },
	//   "port": {
	//     "value": "8080",
	//     "type": "int",
	//     "description": "HTTP port"
	//   }
	// }
}

// ExampleJSONSchema writes the schema an editor validates a config file
// against.
func ExampleJSONSchema() {
	type AppConfig struct {
		Port int `config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP port"`
	}
	schema, err := inspect.JSONSchema[AppConfig]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(schema))

	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "additionalProperties": false,
	//   "patternProperties": {
	//     "^x-": true
	//   },
	//   "properties": {
	//     "port": {
	//       "default": 8080,
	//       "description": "HTTP port",
	//       "maximum": 65535,
	//       "minimum": 1,
	//       "type": "integer",
	//       "x-config-validation": [
	//         "min",
	//         "max"
	//       ],
	//       "x-reload": "restart"
	//     }
	//   },
	//   "title": "inspect_test.AppConfig",
	//   "type": "object"
	// }
}
