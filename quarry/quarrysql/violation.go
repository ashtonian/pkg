package quarrysql

import (
	"errors"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// SQLite's extended result codes of the constraint violations the
// provider classifies.
const (
	constraintCheck      = 275
	constraintForeignKey = 787
	constraintPrimaryKey = 1555
	constraintUnique     = 2067
)

// The messages SQLite writes for the violations it classifies
// (sqlite3_errmsg), which every driver's error carries: a unique
// violation's names its columns as table.column, or the index over an
// expression it violated; a check's names its constraint, or its
// expression when it has no name; a foreign key's names nothing.
const (
	uniqueFailed     = "UNIQUE constraint failed: "
	checkFailed      = "CHECK constraint failed: "
	foreignKeyFailed = "FOREIGN KEY constraint failed"
)

// coded is a driver's error that reports SQLite's extended result code,
// as modernc.org/sqlite's does, and appends it to SQLite's message as
// " (2067)".
type coded interface {
	error
	Code() int
}

// violation is the constraint violation err, a statement's failure,
// reports. Its kind is the extended result code's where the driver
// reports one (SQLITE_CONSTRAINT_UNIQUE and _PRIMARYKEY, _FOREIGNKEY,
// _CHECK), so a trigger's RAISE of the same text is none, and the
// message's otherwise; its columns, or the constraint's name, are the
// message's: the driver's own, without the code it appends. A NOT NULL
// violation is none.
func violation(err error) (backend.Violation, bool) {
	msg := err.Error()
	driver, hasCode := errors.AsType[coded](err)
	if hasCode {
		appended := " (" + strconv.Itoa(driver.Code()) + ")"
		msg = strings.TrimSuffix(driver.Error(), appended)
	}
	kind, detail, found := constraintMessage(msg)
	if !found {
		return backend.Violation{}, false
	}
	if hasCode {
		var ok bool
		kind, ok = constraintKind(driver.Code())
		if !ok {
			return backend.Violation{}, false
		}
	}
	v := backend.Violation{Kind: kind, Err: err}
	switch kind {
	case core.ConstraintUnique:
		v.Constraint, v.Columns = uniqueDetail(detail)
	case core.ConstraintCheck:
		v.Constraint = detail
	}
	return v, true
}

// constraintKind is the kind of violation an extended result code
// reports.
func constraintKind(code int) (core.ConstraintKind, bool) {
	switch code {
	case constraintUnique, constraintPrimaryKey:
		return core.ConstraintUnique, true
	case constraintForeignKey:
		return core.ConstraintReference, true
	case constraintCheck:
		return core.ConstraintCheck, true
	}
	return 0, false
}

// constraintMessage finds SQLite's message of a violation in msg, a
// driver's error text ending with it, and is its kind and what follows
// the message's prefix.
func constraintMessage(msg string) (core.ConstraintKind, string, bool) {
	if strings.Contains(msg, foreignKeyFailed) {
		return core.ConstraintReference, "", true
	}
	for _, m := range []struct {
		prefix string
		kind   core.ConstraintKind
	}{{uniqueFailed, core.ConstraintUnique}, {checkFailed, core.ConstraintCheck}} {
		_, detail, found := strings.Cut(msg, m.prefix)
		if found {
			return m.kind, detail, true
		}
	}
	return 0, "", false
}

// uniqueDetail is a unique violation's detail as the index over an
// expression it names (index 'name'), or as its columns, each written
// table.column.
func uniqueDetail(detail string) (string, []string) {
	name, isIndex := strings.CutPrefix(detail, "index '")
	if isIndex {
		name = strings.TrimSuffix(name, "'")
		return name, nil
	}
	parts := strings.Split(detail, ", ")
	columns := make([]string, len(parts))
	for i, part := range parts {
		_, column, qualified := strings.Cut(part, ".")
		if !qualified {
			column = part
		}
		columns[i] = column
	}
	return "", columns
}
