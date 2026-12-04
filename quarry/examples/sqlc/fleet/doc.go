// Package fleet is quarry and sqlc in one application: a tenant's devices,
// which quarry serves to clients (lists they filter, sort and page, writes
// held to their scope), and an audit trail of who changed them, which
// sqlc's generated queries write and report on.
//
// A write and its audit entry run in one transaction: quarry's statements
// through Resource.In on the application's transaction (quarrypgx.Tx,
// quarrysql.Tx), sqlc's through its generated New on the same one, so both
// are kept or neither is. Device is the application's own type, carrying
// quarry's tags; sqlc's generated model stays inside the queries that
// return it and is mapped to Device where a fixed query returns devices.
// The guide is docs/sqlc.md in the quarry module.
package fleet
