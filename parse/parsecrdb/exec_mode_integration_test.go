//go:build integration

package parsecrdb_test

import (
	"errors"
	"maps"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/parsecrdb/internal/crdbtest"
)

// person is a row whose name is a CITEXT column and whose code a column of
// a domain over STRING.
type person struct {
	ID   string `json:"id"   db:"id"   parse:"filter,sort"`
	Name string `json:"name" db:"name" parse:"filter,sort,patch"`
	Code string `json:"code" db:"code" parse:"filter,sort,patch"`
}

// execModes are pgx's query execution modes, by name.
func execModes() map[string]pgx.QueryExecMode {
	modes := map[string]pgx.QueryExecMode{
		"cache statement": pgx.QueryExecModeCacheStatement,
		"cache describe":  pgx.QueryExecModeCacheDescribe,
		"describe exec":   pgx.QueryExecModeDescribeExec,
		"exec":            pgx.QueryExecModeExec,
		"simple protocol": pgx.QueryExecModeSimpleProtocol,
	}
	return modes
}

// people is a fresh schema holding three people, and its pool config.
func people(t *testing.T) *pgxpool.Config {
	t.Helper()
	config := crdbtest.PoolConfig(t)
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config.Copy())
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	for _, stmt := range []string{
		`CREATE DOMAIN short_code AS STRING CHECK (length(VALUE) <= 8)`,
		`CREATE TABLE people (id STRING PRIMARY KEY, name CITEXT NOT NULL, code short_code NOT NULL)`,
		`INSERT INTO people VALUES ('a', 'Bob', 'x1'), ('b', 'Carol', 'x2'), ('c', 'dave', 'x3')`,
	} {
		_, err = pool.Exec(crdbtest.Context(t), stmt)
		require.NoError(t, err, stmt)
	}
	return config
}

// listIDs lists r's rows for the query's values, every page of it, and
// returns their ids in the order the pages hold them.
func listIDs(t *testing.T, r *parse.Resource[person], query url.Values) ([]string, error) {
	t.Helper()
	values := maps.Clone(query)
	var ids []string
	for {
		req, err := r.ParseList(values)
		require.NoError(t, err)
		page, err := r.List(crdbtest.Context(t), req, parse.Scope{})
		if err != nil {
			return ids, err
		}
		for _, p := range page.Items {
			ids = append(ids, p.ID)
		}
		if !page.PageInfo.HasNextPage {
			return ids, nil
		}
		values.Set(filter.ParamCursor, string(page.PageInfo.EndCursor))
	}
}

// refusedIn is the SQLSTATE CockroachDB answers a case with in each
// execution mode it refuses the case in, by the mode's name.
type refusedIn map[string]string

// assertRunsOrRefused holds err to what the case does in mode: no error,
// or CockroachDB's refusal with the SQLSTATE refused names.
func assertRunsOrRefused(t *testing.T, refused refusedIn, mode string, err error) bool {
	t.Helper()
	code, isRefused := refused[mode]
	if !isRefused {
		noError := assert.NoError(t, err)
		return noError
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "refused in %s with a server error: %v", mode, err)
	assert.Equal(t, code, pgErr.Code, pgErr.Message)
	return false
}

// A CITEXT column and a domain-typed one, filtered, sought and updated in
// every pgx execution mode. CockroachDB v26.4 refuses two of them:
//   - a CITEXT $in in the simple protocol, where pgx writes the set as an
//     untyped array literal ('{bob,CAROL}') CockroachDB does not type as
//     CITEXT[] (22023);
//   - an update writing a domain-typed column in every mode but the simple
//     protocol: CockroachDB types SET code = $1's parameter as the domain,
//     and reads a domain parameter in no format pgx sends (XX000). The
//     guarded update binds the same parameter in its change predicate too,
//     which types it as STRING.
func TestEveryExecMode_CitextAndDomainColumns(t *testing.T) {
	config := people(t)
	extended := refusedIn{"cache statement": "XX000", "cache describe": "XX000", "describe exec": "XX000", "exec": "XX000"}
	lists := []struct {
		name    string
		values  url.Values
		want    []string
		refused refusedIn
	}{
		{"citext $eq", url.Values{filter.ParamFilter: {`{"name":"BOB"}`}}, []string{"a"}, nil},
		{"citext $in", url.Values{filter.ParamFilter: {`{"name":{"$in":["bob","CAROL"]}}`}}, []string{"a", "b"}, refusedIn{"simple protocol": "22023"}},
		{"citext seek", url.Values{filter.ParamSort: {"name"}, filter.ParamPageSize: {"1"}}, []string{"a", "b", "c"}, nil},
		{"domain $eq", url.Values{filter.ParamFilter: {`{"code":"x1"}`}}, []string{"a"}, nil},
		{"domain $in", url.Values{filter.ParamFilter: {`{"code":{"$in":["x1","x2"]}}`}}, []string{"a", "b"}, nil},
		{"domain seek", url.Values{filter.ParamSort: {"-code"}, filter.ParamPageSize: {"1"}}, []string{"c", "b", "a"}, nil},
	}
	updates := []struct {
		name, patch string
		opts        []parse.UpdateOption
		refused     refusedIn
	}{
		{"citext update", `{"name":"Bob"}`, nil, nil},
		{"citext guarded update", `{"name":"Bob"}`, []parse.UpdateOption{parse.SkipUnchanged()}, nil},
		{"domain update", `{"code":"x1"}`, nil, extended},
		{"domain guarded update", `{"code":"x1"}`, []parse.UpdateOption{parse.SkipUnchanged()}, nil},
	}
	for mode, execMode := range execModes() {
		t.Run(mode, func(t *testing.T) {
			modeConfig := config.Copy()
			modeConfig.ConnConfig.DefaultQueryExecMode = execMode
			pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), modeConfig)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			p, _ := crdbtest.ProviderOn(t, pool)
			r := parse.MustResource[person](p, "people")
			for _, l := range lists {
				t.Run(l.name, func(t *testing.T) {
					ids, err := listIDs(t, r, l.values)
					if assertRunsOrRefused(t, l.refused, mode, err) {
						assert.Equal(t, l.want, ids)
					}
				})
			}
			for _, u := range updates {
				t.Run(u.name, func(t *testing.T) {
					parsed, err := r.ParseMergePatch([]byte(u.patch))
					require.NoError(t, err)
					_, err = r.Update(crdbtest.Context(t), parsed, parse.ByID("a"), parse.Scope{}, u.opts...)
					assertRunsOrRefused(t, u.refused, mode, err)
				})
			}
		})
	}
}
