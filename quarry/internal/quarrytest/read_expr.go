//go:build unit || integration || concurrency

package quarrytest

import (
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// ComputedAccount reads four columns accounts has no column for: a count of
// its memberships, its groups' keys, its nullable email as text, and a
// hidden contact only server policies name.
type ComputedAccount struct {
	ID          int     `json:"id"           db:"id"           quarry:"filter,sort"`
	TenantID    string  `json:"-"            db:"tenant_id"`
	Name        string  `json:"name"         db:"name"         quarry:"filter,sort,patch"`
	Email       string  `json:"email"        db:"email"        quarry:"filter,sort,search"`
	MemberCount int     `json:"member_count" db:"member_count" quarry:"filter,sort,facet"`
	GroupIDs    []int64 `json:"group_ids"    db:"group_ids"`
	Contact     string  `json:"-"            db:"contact"`
}

// AccessGroup is a group accounts belong to through account_groups; its
// size is a count of them.
type AccessGroup struct {
	ID       int64  `json:"id"   db:"id"   quarry:"filter"`
	TenantID string `json:"-"    db:"tenant_id"`
	Size     int    `json:"size" db:"size" quarry:"filter"`
}

// AccountTenant has its tenant's accounts.
type AccountTenant struct {
	ID string `json:"id" db:"id" quarry:"filter"`
}

// accountMembership belongs to an account.
type accountMembership struct {
	ID        int `json:"id"         db:"id"         quarry:"filter"`
	AccountID int `json:"account_id" db:"account_id" quarry:"filter"`
}

// ComputedAccountFixture: accounts 1–5 of t1 hold 2, 1, 2, 0 and 1
// memberships (ties on the count), account 2 has no email, and t2's
// account 6 has the most memberships of all. Account 1 is in groups 10 and
// 20, account 2 in group 20 and account 3 in group 30, so group 20 alone
// has two accounts.
func ComputedAccountFixture() []string {
	fixture := []string{
		`CREATE TABLE tenants (id TEXT PRIMARY KEY)`,
		`INSERT INTO tenants VALUES ('t1'), ('t2')`,
		`CREATE TABLE accounts (id INTEGER PRIMARY KEY, tenant_id TEXT NOT NULL, name TEXT NOT NULL, email TEXT)`,
		`CREATE TABLE memberships (id INTEGER PRIMARY KEY, account_id INTEGER NOT NULL)`,
		`CREATE TABLE access_groups (id INTEGER PRIMARY KEY, tenant_id TEXT NOT NULL)`,
		`CREATE TABLE account_groups (account_id INTEGER NOT NULL, group_id INTEGER NOT NULL, PRIMARY KEY (account_id, group_id))`,
		`INSERT INTO accounts VALUES (1, 't1', 'a', 'a@example.com'), (2, 't1', 'b', NULL), (3, 't1', 'c', 'c@example.com'), (4, 't1', 'd', 'd@example.com'), (5, 't1', 'e', 'e@example.com'), (6, 't2', 'f', 'f@example.com')`,
		`INSERT INTO memberships VALUES (1, 1), (2, 1), (3, 2), (4, 3), (5, 3), (6, 5), (7, 6), (8, 6), (9, 6)`,
		`INSERT INTO access_groups VALUES (10, 't1'), (20, 't1'), (30, 't1')`,
		`INSERT INTO account_groups VALUES (1, 20), (1, 10), (2, 20), (3, 30)`,
	}
	return fixture
}

const (
	GroupSizeExpr      = "SELECT count(*) FROM account_groups ag WHERE ag.group_id = access_groups.id"
	MemberCountExpr    = "SELECT count(*) FROM memberships m WHERE m.account_id = accounts.id"
	PgEmailExpr        = "coalesce(accounts.email, '')"
	SqliteEmailExpr    = "ifnull(accounts.email, '')"
	PgContactExpr      = "coalesce(accounts.email, accounts.name)"
	SqliteContactExpr  = "ifnull(accounts.email, accounts.name)"
	PgGroupIDsExpr     = "array(SELECT g.group_id FROM account_groups g WHERE g.account_id = accounts.id ORDER BY g.group_id)"
	SqliteGroupIDsExpr = "SELECT json_group_array(group_id) FROM (SELECT g.group_id FROM account_groups g WHERE g.account_id = accounts.id ORDER BY g.group_id)"
)

// emailExpr reads the nullable email through each dialect's own function.
func emailExpr(d filter.Dialect) (string, error) {
	_, sqlite := d.(filter.SQLiteDialect)
	if sqlite {
		return SqliteEmailExpr, nil
	}
	return PgEmailExpr, nil
}

// contactExpr is the account's email, or its name without one.
func contactExpr(d filter.Dialect) (string, error) {
	_, sqlite := d.(filter.SQLiteDialect)
	if sqlite {
		return SqliteContactExpr, nil
	}
	return PgContactExpr, nil
}

// GroupIDsExpr is the account's group keys: a native array on PostgreSQL
// and CockroachDB, JSON text on SQLite, as quarry holds arrays on each.
func GroupIDsExpr(d filter.Dialect) (string, error) {
	switch d.(type) {
	case filter.PostgresDialect, filter.CockroachDialect:
		return PgGroupIDsExpr, nil
	case filter.SQLiteDialect:
		return SqliteGroupIDsExpr, nil
	}
	return "", filter.ErrUnsupportedDialect
}

// ComputedDefinitions are the computed-column fixture: access groups, the
// accounts in them, tenants of accounts and memberships of an account.
type ComputedDefinitions struct {
	Groups      *quarry.Definition[AccessGroup]
	Accounts    *quarry.Definition[ComputedAccount]
	Tenants     *quarry.Definition[AccountTenant]
	Memberships *quarry.Definition[accountMembership]
}

// NewComputedDefinitions declares the fixture, accounts' group keys read
// through groupIDs.
func NewComputedDefinitions(groupIDs quarry.ColumnExpr) ComputedDefinitions {
	defs := ComputedDefinitions{
		Groups:      quarry.MustDefine[AccessGroup]("access_groups", quarry.TenantColumn("tenant_id"), quarry.ReadExpr("size", quarry.SQL(GroupSizeExpr))),
		Accounts:    quarry.MustDefine[ComputedAccount]("accounts", ComputedAccountOptions(groupIDs)...),
		Tenants:     quarry.MustDefine[AccountTenant]("tenants"),
		Memberships: quarry.MustDefine[accountMembership]("memberships"),
	}
	return defs
}

// Relations relate accounts and their groups both ways, and tenants and
// memberships to accounts: filters reach computed columns through
// has-many, many-to-many and belongs-to relations, at depth 2, and around
// the accounts–groups cycle. A tenant's shared_accounts are any tenant's
// the policy for accounts admits (Scope.Related).
func (d ComputedDefinitions) Relations() []quarry.ModelRelation {
	relations := []quarry.ModelRelation{
		quarry.Related(d.Accounts, "groups", quarry.ManyToMany(d.Groups, quarry.Through("account_groups", "account_id", "group_id"), quarry.Writable(), quarry.Includable(), quarry.Indexed())),
		quarry.Related(d.Groups, "accounts", quarry.ManyToMany(d.Accounts, quarry.Through("account_groups", "group_id", "account_id"), quarry.Indexed())),
		quarry.Related(d.Tenants, "accounts", quarry.HasMany(d.Accounts, "tenant_id", quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(d.Tenants, "shared_accounts", quarry.HasMany(d.Accounts, "tenant_id", quarry.Indexed(), quarry.Includable(), quarry.PolicyScoped(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(d.Memberships, "account", quarry.BelongsTo(d.Accounts, "account_id")),
	}
	return relations
}

// NewComputedResources binds the fixture's model on p, so its resources
// read p's dialect's expressions.
func NewComputedResources(tb testing.TB, p *quarry.Provider) (*quarry.Resource[AccessGroup], *quarry.Resource[ComputedAccount], *quarry.Resource[AccountTenant], *quarry.Resource[accountMembership]) {
	tb.Helper()
	defs := NewComputedDefinitions(GroupIDsExpr)
	model := quarry.MustModel(defs.Relations()...)
	bound := BindModel(tb, model, p)
	groups := quarry.Of(bound, defs.Groups)
	accounts := quarry.Of(bound, defs.Accounts)
	tenants := quarry.Of(bound, defs.Tenants)
	memberships := quarry.Of(bound, defs.Memberships)
	return groups, accounts, tenants, memberships
}

// ComputedAccountOptions declares accounts and its computed columns, its
// group keys read through groupIDs.
func ComputedAccountOptions(groupIDs quarry.ColumnExpr, opts ...quarry.ResourceOption) []quarry.ResourceOption {
	computedAccountOptions := append([]quarry.ResourceOption{
		quarry.TenantColumn("tenant_id"), quarry.PageSize(2, 10),
		quarry.ReadExpr("member_count", quarry.SQL(MemberCountExpr)),
		quarry.ReadExpr("email", emailExpr),
		quarry.ReadExpr("group_ids", groupIDs),
		quarry.ReadExpr("contact", contactExpr),
	}, opts...)
	return computedAccountOptions
}
