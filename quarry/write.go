package quarry

import (
	"fmt"
	"slices"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// An option names the writes it applies to by the interfaces it
// implements, so a call takes exactly the options that apply to it and the
// compiler refuses the rest.
type (
	// CreateOption configures a create.
	CreateOption interface{ applyCreate(*createConfig) }
	// UpdateOption configures an update: Update, UpdateBatch and their
	// builds (BuildUpdate, BuildUpdateBatch).
	UpdateOption interface{ applyUpdate(*updateConfig) }
	// DeleteOption configures a delete: Delete and its build
	// (BuildDelete).
	DeleteOption interface{ applyDelete(*deleteConfig) }
	// WriteOption configures every write: a create, an update and a
	// delete.
	WriteOption interface {
		CreateOption
		UpdateOption
		DeleteOption
	}
)

// writeConfig is what an option every write takes sets.
type writeConfig struct {
	// stamps are the stamps the call named, each column once, in the order
	// first named.
	stamps []callStamp
	limits Limits
}

// callStamp is a column a call stamps: with at, or with sql, an
// expression the database evaluates, when it is set.
type callStamp struct {
	column, sql string
	at          time.Time
}

// stamp records s, replacing an earlier stamp of its column in place.
func (c *writeConfig) stamp(s callStamp) {
	i := slices.IndexFunc(c.stamps, func(prev callStamp) bool {
		same := prev.column == s.column
		return same
	})
	if i >= 0 {
		c.stamps[i] = s
		return
	}
	c.stamps = append(c.stamps, s)
}

type createConfig struct {
	writeConfig
	conflict *conflictOption
}

type updateConfig struct {
	writeConfig
	increments    []string
	skipUnchanged bool
}

type deleteConfig struct {
	writeConfig
	hard, requireAll bool
}

// writeOption is an option every write takes.
type writeOption func(*writeConfig)

func (o writeOption) applyCreate(c *createConfig) { o(&c.writeConfig) }
func (o writeOption) applyUpdate(c *updateConfig) { o(&c.writeConfig) }
func (o writeOption) applyDelete(c *deleteConfig) { o(&c.writeConfig) }

// createOption is an option only a create takes.
type createOption func(*createConfig)

func (o createOption) applyCreate(c *createConfig) { o(c) }

// updateOption is an option only an update takes.
type updateOption func(*updateConfig)

func (o updateOption) applyUpdate(c *updateConfig) { o(c) }

// applyUpdate makes c, a configuration composed in full, an option: an
// update a create composes runs under it as it stands.
func (c updateConfig) applyUpdate(to *updateConfig) { *to = c }

// Stamp sets column to at on every row the write writes: an update's
// rows whose columns or relation memberships it writes, and a soft
// delete's rows; a hard delete writes no column and refuses it. A later
// Stamp or StampSQL of the same column replaces it; each column is
// stamped once. A Stamp of the UpdatedAt column replaces the resource
// clock's time for the call. The key, tenant, soft-delete and CreatedAt
// columns are quarry's and refused.
func Stamp(column string, at time.Time) WriteOption {
	stamp := writeOption(func(c *writeConfig) { c.stamp(callStamp{column: column, at: at}) })
	return stamp
}

// StampSQL is Stamp with expr, trusted server SQL the database evaluates
// such as NOW(): the database's clock. A provider that evaluates no SQL
// refuses it (ErrUnsupported).
func StampSQL(column, expr string) WriteOption {
	stampSQL := writeOption(func(c *writeConfig) { c.stamp(callStamp{column: column, sql: expr}) })
	return stampSQL
}

// WithLimits bounds the call's write (Limits), overriding the resource's
// WriteLimits limit by limit: a limit it leaves zero takes the resource's.
// A negative limit is refused.
func WithLimits(l Limits) WriteOption {
	withLimits := writeOption(func(c *writeConfig) { c.limits = l })
	return withLimits
}

// Increment sets column, an integer column, to one more than it holds on
// every row an update writes, its columns or its relation memberships: a
// counter the server moves, whatever the patch says. The statement's
// RETURNING reports the moved value. Each Increment adds a column; it
// composes with the stamps. The key, tenant, soft-delete and lifecycle
// columns are refused.
func Increment(column string) UpdateOption {
	increment := updateOption(func(c *updateConfig) { c.increments = append(c.increments, column) })
	return increment
}

// SkipUnchanged updates only the target rows the patch's columns change: the
// UPDATE's WHERE also requires one of them to read back other than it does,
// so a row the patch leaves as it is keeps its stamps and its counters,
// and RETURNING reports only the rows that changed. A row whose relation
// memberships the patch moves is changed all the same (UpdatePlan.Touch).
// UpdatePlan.Current, run first, reads every target row, changed or not. A
// patch that assigns no column is unaffected: its Owner returns every
// target row already.
func SkipUnchanged() UpdateOption {
	skipUnchanged := updateOption(func(c *updateConfig) { c.skipUnchanged = true })
	return skipUnchanged
}

// limits are the call's limits over the resource's, refusing a negative
// one.
func (r *resourceCore) limits(call Limits) (Limits, error) {
	err := call.check("WithLimits")
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return Limits{}, err
	}
	limits := call.over(r.writes.limits)
	return limits, nil
}

// stamps are the stamps of an update at now: the declared UpdatedAt column
// first, at the later of now and one step past the stamp each row holds
// (stampStep) unless the call stamps it, then the call's other stamps,
// each checked against the resource. A StampSQL on a provider that
// evaluates no SQL is ErrUnsupported.
func (r *resourceCore) stamps(calls []callStamp, now time.Time) ([]backend.Stamp, error) {
	var stamps []backend.Stamp
	updatedAt := r.writes.updatedAt
	if updatedAt != "" {
		step := r.stampStep(updatedAt)
		stamps = append(stamps, backend.Stamp{Column: updatedAt, At: now, Step: step})
	}
	for _, call := range calls {
		err := r.checkStamp(call)
		if err != nil {
			return nil, err
		}
		stamp := backend.Stamp{Column: call.column, At: call.at, SQL: call.sql}
		if call.column == updatedAt {
			stamps[0] = stamp
			continue
		}
		stamps = append(stamps, stamp)
	}
	return stamps, nil
}

// stampStep is how far past the stamp a row holds an update stamps column,
// the declared UpdatedAt: a microsecond on every provider, or the column's
// resolution where the catalog check read a coarser one (timestamptz(3)
// steps by a millisecond), since the database rounds a finer step back to
// the stamp the row holds. A statement built before the check has read the
// catalog (Provider.Check) steps by a microsecond.
func (r *resourceCore) stampStep(column string) time.Duration {
	declared, _ := r.provider.typing().Column(r.table, column)
	step := max(declared.Resolution, time.Microsecond)
	return step
}

// checkStamp refuses a stamp of a column that is not the resource's, is
// computed, is one quarry writes itself (checkServerWrite), or has no time.
func (r *resourceCore) checkStamp(s callStamp) error {
	_, ok := r.tableColumns[s.column]
	if !ok || !core.IsIdentifier(s.column) {
		err := fmt.Errorf("quarry: %s: stamp column %q is not a column of the resource", r.table, s.column)
		return err
	}
	if r.computed(s.column) {
		err := r.readExprs.writeError(s.column, "is stamped")
		return err
	}
	err := r.checkServerWrite(s.column, r.writes.updatedAt)
	if err != nil {
		err = fmt.Errorf("quarry: %s: stamp: %w", r.table, err)
		return err
	}
	if s.sql == "" && s.at.IsZero() {
		err = fmt.Errorf("quarry: %s: stamp column %q has no time", r.table, s.column)
		return err
	}
	if s.sql != "" {
		err = r.provider.supports(r.table, backend.StampSQL)
		if err != nil {
			return err
		}
	}
	return nil
}

// increments are the call's increments, each checked against the
// resource.
func (r *resourceCore) increments(calls []string) ([]string, error) {
	var increments []string
	for _, col := range calls {
		t, ok := r.tableColumns[col]
		if !ok || !core.IsIdentifier(col) {
			err := fmt.Errorf("quarry: %s: increment column %q is not a column of the resource", r.table, col)
			return nil, err
		}
		if r.computed(col) {
			err := r.readExprs.writeError(col, "is incremented")
			return nil, err
		}
		err := r.checkServerWrite(col, "")
		if err != nil {
			err = fmt.Errorf("quarry: %s: increment: %w", r.table, err)
			return nil, err
		}
		typeOf := core.TypeOf(t)
		if typeOf.Type != core.FieldTypeInt {
			err = fmt.Errorf("quarry: %s: increment column %q is not an integer column", r.table, col)
			return nil, err
		}
		increments = append(increments, col)
	}
	return increments, nil
}

// checkServerWrite refuses a write option's column when quarry writes it
// itself: the soft-delete column, and a lifecycle column other than
// allowed. The key and tenant columns are the composed update's identity
// check's (backend.Resource.CheckUpdate), which refuses them alike from a
// patch and from an option.
func (r *declaration) checkServerWrite(column, allowed string) error {
	if column == r.deleted {
		err := fmt.Errorf("writes the deleted column %q", column)
		return err
	}
	option, lifecycle := r.writes.lifecycleColumns()[column]
	if lifecycle && column != allowed {
		err := fmt.Errorf("writes the %s column %q, which quarry writes", option, column)
		return err
	}
	return nil
}
