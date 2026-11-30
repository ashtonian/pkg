//go:build unit || integration || concurrency

package quarrysql_test

import (
	"context"
	"database/sql/driver"
)

// connector opens dsn through driver, which it need not be registered
// under a name for.
type connector struct {
	driver driver.Driver
	dsn    string
}

func (c connector) Connect(context.Context) (driver.Conn, error) {
	connect, err := c.driver.Open(c.dsn)
	return connect, err
}

func (c connector) Driver() driver.Driver { return c.driver }
