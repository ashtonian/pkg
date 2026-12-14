package quarry

import (
	"time"

	"github.com/ashtonian/pkg/quarry/core"
)

// The default waits of a RetryPolicy, which the PostgreSQL and CockroachDB
// providers take when they are given none (quarrypgx.Retries,
// quarrycrdb.Retries, and each Config's retry_backoff and
// retry_backoff_max).
const (
	DefaultRetryBackoff    = 10 * time.Millisecond
	DefaultRetryBackoffMax = time.Second
)

// RetryPolicy bounds how a provider runs a transaction of its own again
// after the database aborted it to keep transactions serializable or to
// break a deadlock (ErrSerialization), and a one-snapshot list's
// (OneSnapshot) after a COMMIT whose outcome is unknown too
// (core.RetryPolicy).
type RetryPolicy = core.RetryPolicy
