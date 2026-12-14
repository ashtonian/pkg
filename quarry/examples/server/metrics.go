package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// metricsNamespace prefixes every metric the example defines.
const metricsNamespace = "quarry_example"

// metricsRoute is the one route the metrics endpoint serves.
const metricsRoute = "GET /metrics"

// The pools a stage ran on, and a database's pools are labelled by.
const (
	poolWriter = "writer"
	poolReader = "reader"
)

// The database's verdicts fail counts.
const (
	verdictSerialization = "serialization_failure"
	verdictCommitUnknown = "commit_unknown"
)

// newRegistry is the registry the metrics endpoint serves, holding the Go
// runtime's and the process's collectors.
func newRegistry() (*prometheus.Registry, error) {
	reg := prometheus.NewRegistry()
	err := reg.Register(collectors.NewGoCollector())
	if err == nil {
		err = reg.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	}
	if err != nil {
		err = fmt.Errorf("registering the runtime collectors: %w", err)
		return nil, err
	}
	return reg, nil
}

// metrics are what the example measures of its requests: the stages the
// provider runs, as its observer, and the database verdicts fail answers.
type metrics struct {
	stages   stageTimer
	verdicts *prometheus.CounterVec
}

// newMetrics registers the example's metrics on reg; now times each stage.
func newMetrics(reg prometheus.Registerer, now func() time.Time) (*metrics, error) {
	seconds := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: metricsNamespace,
		Name:      "stage_duration_seconds",
		Help:      "Time each stage the provider runs takes, by operation, stage, the pool it ran on (writer or reader) and outcome (ok, error, not_run, panicked). Pool saturation shows in the acquire stage on PostgreSQL and CockroachDB; SQLite has no acquire stage, and its pool's wait shows in go_sql_wait_duration_seconds_total.",
		// Half-decades from 100µs, an in-memory SQLite statement, to 10s,
		// past the default request timeout.
		Buckets: prometheus.ExponentialBucketsRange(0.0001, 10, 11),
	}, []string{"operation", "stage", "pool", "outcome"})
	verdicts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: metricsNamespace,
		Name:      "transaction_verdicts_total",
		Help:      "Requests the database answered with an abort to keep transactions serializable (serialization_failure, answered 503 E5005) or an unanswered COMMIT (commit_unknown, answered 500 E5002), whether or not the client was still there to answer.",
	}, []string{"verdict"})
	// Both verdicts are exported from the start, so a rate over them has a
	// zero to start from.
	verdicts.WithLabelValues(verdictSerialization)
	verdicts.WithLabelValues(verdictCommitUnknown)
	err := reg.Register(seconds)
	if err == nil {
		err = reg.Register(verdicts)
	}
	if err != nil {
		err = fmt.Errorf("registering the example's metrics: %w", err)
		return nil, err
	}
	m := &metrics{stages: stageTimer{seconds: seconds, now: now}, verdicts: verdicts}
	return m, nil
}

// verdict counts one of the database's verdicts on a request.
func (m *metrics) verdict(v string) {
	m.verdicts.WithLabelValues(v).Inc()
}

// stageTimer is the provider's observer: it times each stage into seconds.
type stageTimer struct {
	seconds *prometheus.HistogramVec
	now     func() time.Time
}

type stageStartKey struct{}

func (o stageTimer) StageStart(ctx context.Context, _ quarry.Stage) context.Context {
	started := context.WithValue(ctx, stageStartKey{}, o.now())
	return started
}

func (o stageTimer) StageEnd(ctx context.Context, s quarry.Stage, end quarry.StageEnd) {
	start, ok := ctx.Value(stageStartKey{}).(time.Time)
	if !ok {
		return
	}
	pool := poolWriter
	if s.Reader {
		pool = poolReader
	}
	outcome := stageOutcome(end.Err)
	elapsed := o.now().Sub(start)
	o.seconds.WithLabelValues(string(s.Operation), string(s.Name), pool, outcome).Observe(elapsed.Seconds())
}

// stageOutcome labels a stage by how it ended. A stage of a batch that
// never ran, or that a panic unwound, is told from one that failed, so the
// error series times statements alone.
func stageOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, quarry.ErrStageNotRun):
		return "not_run"
	case errors.Is(err, quarry.ErrStagePanicked):
		return "panicked"
	}
	return "error"
}

// pgxPooled is a PostgreSQL or CockroachDB database: its pool, and its
// reader's, nil for none.
type pgxPooled interface {
	Pool() *pgxpool.Pool
	Reader() *pgxpool.Pool
}

// sqlitePooled is a SQLite database: its pool, its reader's, nil for none,
// and how its statement cache served the statements run on both.
type sqlitePooled interface {
	DB() *sql.DB
	Reader() *sql.DB
	Statements() quarrysql.StatementStats
}

// Each provider the example links has its pools' collectors.
var (
	_ pgxPooled    = (*quarrypgx.Database)(nil)
	_ pgxPooled    = (*quarrycrdb.Database)(nil)
	_ sqlitePooled = (*quarrysql.Database)(nil)
)

// registerDatabase registers the collectors of db's pools on reg: pgxpool's
// statistics on PostgreSQL and CockroachDB; database/sql's and the
// statement cache's on SQLite.
func registerDatabase(reg prometheus.Registerer, db quarryprovider.Database) error {
	var cs []prometheus.Collector
	switch d := db.(type) {
	case pgxPooled:
		pools := newPgxPoolCollector(d.Pool(), d.Reader())
		cs = append(cs, pools)
	case sqlitePooled:
		writer := collectors.NewDBStatsCollector(d.DB(), poolWriter)
		statements := newStatementCollector(d)
		cs = append(cs, writer, statements)
		readerDB := d.Reader()
		if readerDB != nil {
			reader := collectors.NewDBStatsCollector(readerDB, poolReader)
			cs = append(cs, reader)
		}
	default:
		err := fmt.Errorf("registering pool metrics: no collector for provider %s", db.Provider().Name())
		return err
	}
	for _, c := range cs {
		err := reg.Register(c)
		if err != nil {
			err = fmt.Errorf("registering pool metrics: %w", err)
			return err
		}
	}
	return nil
}

// pgxPoolCollector exports pgxpool's statistics of a database's pools,
// read as each scrape gathers them.
type pgxPoolCollector struct {
	pools map[string]*pgxpool.Pool

	acquired, idle, constructing, total, max                            *prometheus.Desc
	acquires, acquireSeconds, emptyAcquires, emptyWaitSeconds, canceled *prometheus.Desc
}

// newPgxPoolCollector exports writer's statistics, and reader's when it is
// not nil.
func newPgxPoolCollector(writer, reader *pgxpool.Pool) *pgxPoolCollector {
	pools := map[string]*pgxpool.Pool{poolWriter: writer}
	if reader != nil {
		pools[poolReader] = reader
	}
	desc := func(name, help string) *prometheus.Desc {
		fqName := prometheus.BuildFQName(metricsNamespace, "pgxpool", name)
		d := prometheus.NewDesc(fqName, help, []string{"pool"}, nil)
		return d
	}
	c := &pgxPoolCollector{
		pools:            pools,
		acquired:         desc("acquired_connections", "Connections requests hold."),
		idle:             desc("idle_connections", "Connections open and free."),
		constructing:     desc("constructing_connections", "Connections being opened."),
		total:            desc("total_connections", "Connections acquired, idle and being opened."),
		max:              desc("max_connections", "Most connections the pool opens (max_conns)."),
		acquires:         desc("acquires_total", "Connections acquired."),
		acquireSeconds:   desc("acquire_seconds_total", "Time the acquires counted took."),
		emptyAcquires:    desc("empty_acquires_total", "Acquires that waited for a connection to be released or opened, none being idle."),
		emptyWaitSeconds: desc("empty_acquire_wait_seconds_total", "Time the empty acquires waited."),
		canceled:         desc("canceled_acquires_total", "Acquires whose context ended before a connection was free."),
	}
	return c
}

// Describe sends the descriptors Collect uses, so the two cannot differ.
func (c *pgxPoolCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(c, ch)
}

func (c *pgxPoolCollector) Collect(ch chan<- prometheus.Metric) {
	for name, pool := range c.pools {
		s := pool.Stat()
		ch <- prometheus.MustNewConstMetric(c.acquired, prometheus.GaugeValue, float64(s.AcquiredConns()), name)
		ch <- prometheus.MustNewConstMetric(c.idle, prometheus.GaugeValue, float64(s.IdleConns()), name)
		ch <- prometheus.MustNewConstMetric(c.constructing, prometheus.GaugeValue, float64(s.ConstructingConns()), name)
		ch <- prometheus.MustNewConstMetric(c.total, prometheus.GaugeValue, float64(s.TotalConns()), name)
		ch <- prometheus.MustNewConstMetric(c.max, prometheus.GaugeValue, float64(s.MaxConns()), name)
		ch <- prometheus.MustNewConstMetric(c.acquires, prometheus.CounterValue, float64(s.AcquireCount()), name)
		ch <- prometheus.MustNewConstMetric(c.acquireSeconds, prometheus.CounterValue, s.AcquireDuration().Seconds(), name)
		ch <- prometheus.MustNewConstMetric(c.emptyAcquires, prometheus.CounterValue, float64(s.EmptyAcquireCount()), name)
		ch <- prometheus.MustNewConstMetric(c.emptyWaitSeconds, prometheus.CounterValue, s.EmptyAcquireWaitTime().Seconds(), name)
		ch <- prometheus.MustNewConstMetric(c.canceled, prometheus.CounterValue, float64(s.CanceledAcquireCount()), name)
	}
}

// statementCollector exports how a SQLite database's statement cache
// served the statements run on it (quarrysql.Database.Statements).
type statementCollector struct {
	db        sqlitePooled
	served    *prometheus.Desc
	evictions *prometheus.Desc
}

func newStatementCollector(db sqlitePooled) *statementCollector {
	served := prometheus.NewDesc(prometheus.BuildFQName(metricsNamespace, "sqlite", "statements_total"),
		"Statements run on the database's connections, by how the statement cache served them: hit ran one the connection kept, miss prepared one it then kept, busy prepared one of its own because the one kept for the same SQL was running.",
		[]string{"cache"}, nil)
	evictions := prometheus.NewDesc(prometheus.BuildFQName(metricsNamespace, "sqlite", "statement_cache_evictions_total"),
		"Kept statements finalized to keep another (statement_cache_size).",
		nil, nil)
	c := &statementCollector{db: db, served: served, evictions: evictions}
	return c
}

// Describe sends the descriptors Collect uses, so the two cannot differ.
func (c *statementCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(c, ch)
}

func (c *statementCollector) Collect(ch chan<- prometheus.Metric) {
	stats := c.db.Statements()
	ch <- prometheus.MustNewConstMetric(c.served, prometheus.CounterValue, float64(stats.Hits), "hit")
	ch <- prometheus.MustNewConstMetric(c.served, prometheus.CounterValue, float64(stats.Misses), "miss")
	ch <- prometheus.MustNewConstMetric(c.served, prometheus.CounterValue, float64(stats.Busy), "busy")
	ch <- prometheus.MustNewConstMetric(c.evictions, prometheus.CounterValue, float64(stats.Evictions))
}

// newMetricsHandler serves reg's metrics on GET /metrics, each scrape
// bounded by timeout. A collector that fails leaves its metrics out of the
// scrape and is logged at ERROR, rather than failing the others, and is
// counted in promhttp_metric_handler_errors_total, which it registers on
// reg: one handler per registry.
func newMetricsHandler(reg *prometheus.Registry, log *slog.Logger, timeout time.Duration) http.Handler {
	opts := promhttp.HandlerOpts{
		ErrorLog:      metricsErrorLog{log: log},
		ErrorHandling: promhttp.ContinueOnError,
		Registry:      reg,
		Timeout:       timeout,
	}
	mux := http.NewServeMux()
	mux.Handle(metricsRoute, promhttp.HandlerFor(reg, opts))
	return mux
}

// metricsErrorLog writes what promhttp reports, a collector's or an
// encoding's failure, as an ERROR entry.
type metricsErrorLog struct{ log *slog.Logger }

func (l metricsErrorLog) Println(v ...any) {
	l.log.Error("serving metrics", slog.String("error", fmt.Sprint(v...)))
}
