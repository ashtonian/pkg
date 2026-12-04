package fleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Fleet is a tenant's devices: quarry's resource for what clients shape,
// and sqlc's queries for the audit trail and the reports over it, on one
// database. NewPostgres and NewSQLite build one.
type Fleet struct {
	devices *quarry.Resource[Device]
	store   store
	now     func() time.Time
}

// store is what a Fleet needs of its database beside quarry's resource: a
// transaction quarry's statements and sqlc's queries share, and sqlc's
// fixed queries. Each database's is in its own file (postgres.go,
// sqlite.go), with the sqlc package generated for it.
type store interface {
	begin(ctx context.Context) (txn, error)
	auditTrail(ctx context.Context, tenant, deviceID string) ([]AuditEntry, error)
	activity(ctx context.Context, tenant string) ([]Activity, error)
	unchangedDevices(ctx context.Context, tenant string) ([]Device, error)
}

// txn is one open transaction: quarry's handle on it, which a resource
// runs in (Resource.In) and which commits and rolls it back, and sqlc's
// audit insert bound to it.
type txn struct {
	quarry *quarry.Tx
	audit  func(ctx context.Context, tenant string, entry AuditEntry) error
}

// Register creates device under scope and records actor registering it, in
// one transaction: both are kept, or neither. An entry the database
// refuses (no actor, which the audit table's CHECK constraint refuses)
// rolls the device back. A commit whose outcome is
// unknown is quarry.ErrCommitUnknown: the device and its entry may both be
// stored, so read the device back before registering it again.
func (f *Fleet) Register(ctx context.Context, scope quarry.Scope, actor string, device Device) (Device, error) {
	create, err := f.devices.ServerCreate(device)
	if err != nil {
		err = fmt.Errorf("registering device %s: %w", device.ID, err)
		return Device{}, err
	}
	var created Device
	err = f.inTx(ctx, func(ctx context.Context, tx txn) error {
		devices, err := f.devices.In(tx.quarry)
		if err != nil {
			return err
		}
		result, err := devices.Create(ctx, []*quarry.CreateRequest{create}, scope)
		if err != nil {
			return err
		}
		created = result.Created[0]
		entry := AuditEntry{DeviceID: created.ID, Action: ActionRegistered, Actor: actor, At: created.CreatedAt}
		err = tx.audit(ctx, scope.Tenant, entry)
		return err
	})
	if err != nil {
		err = fmt.Errorf("registering device %s: %w", device.ID, err)
		return Device{}, err
	}
	return created, nil
}

// Update applies a patch, a JSON Merge Patch or a JSON Patch as contentType
// names it, to the device with key id under scope, and records actor
// updating it when the patch changed it, in one transaction. A key the
// scope does not reach is quarry.ErrNotFound. The patch is parsed before
// the transaction begins, so a malformed one holds no connection.
func (f *Fleet) Update(ctx context.Context, scope quarry.Scope, actor, id, contentType string, body io.Reader) (Device, error) {
	parsed, err := f.devices.ParsePatchRequest(contentType, body)
	if err != nil {
		err = fmt.Errorf("updating device %s: %w", id, err)
		return Device{}, err
	}
	key, err := f.devices.ParseKey(id)
	if err != nil {
		err = fmt.Errorf("updating device %s: %w", id, err)
		return Device{}, err
	}
	var updated Device
	err = f.inTx(ctx, func(ctx context.Context, tx txn) error {
		devices, err := f.devices.In(tx.quarry)
		if err != nil {
			return err
		}
		result, err := devices.Update(ctx, parsed, quarry.ByKey(key), scope)
		if err != nil {
			return err
		}
		if len(result.Unchanged) > 0 {
			updated = result.Unchanged[0]
			return nil
		}
		if len(result.Changed) == 0 {
			return quarry.ErrNotFound
		}
		updated = result.Changed[0]
		entry := AuditEntry{DeviceID: updated.ID, Action: ActionUpdated, Actor: actor, At: f.now()}
		err = tx.audit(ctx, scope.Tenant, entry)
		return err
	})
	if err != nil {
		err = fmt.Errorf("updating device %s: %w", id, err)
		return Device{}, err
	}
	return updated, nil
}

// List is a page of the devices under scope that query asks for: its
// filter, flat filters, sort, cursor, page size, facets and field mask
// (filter.Param*), each read and refused as quarry reads them.
func (f *Fleet) List(ctx context.Context, scope quarry.Scope, query url.Values) (*filter.Page[Device], error) {
	req, err := f.devices.ParseList(query)
	if err != nil {
		err = fmt.Errorf("listing devices: %w", err)
		return nil, err
	}
	page, err := f.devices.List(ctx, req, scope)
	if err != nil {
		err = fmt.Errorf("listing devices: %w", err)
		return nil, err
	}
	return page, nil
}

// AuditTrail is every change to the device with key id under scope, oldest
// first.
func (f *Fleet) AuditTrail(ctx context.Context, scope quarry.Scope, id string) ([]AuditEntry, error) {
	tenant, err := tenantOf(scope)
	if err != nil {
		return nil, err
	}
	entries, err := f.store.auditTrail(ctx, tenant, id)
	if err != nil {
		err = fmt.Errorf("reading device %s's audit trail: %w", id, err)
		return nil, err
	}
	return entries, nil
}

// Activity is each actor's changes to the devices under scope, the most
// active first.
func (f *Fleet) Activity(ctx context.Context, scope quarry.Scope) ([]Activity, error) {
	tenant, err := tenantOf(scope)
	if err != nil {
		return nil, err
	}
	activity, err := f.store.activity(ctx, tenant)
	if err != nil {
		err = fmt.Errorf("reading device activity: %w", err)
		return nil, err
	}
	return activity, nil
}

// UnchangedDevices are the devices under scope that no one has updated
// since they were registered, by key: a fixed query sqlc owns, since the
// resource does not model the audit trail, whose rows it maps to Device.
func (f *Fleet) UnchangedDevices(ctx context.Context, scope quarry.Scope) ([]Device, error) {
	tenant, err := tenantOf(scope)
	if err != nil {
		return nil, err
	}
	devices, err := f.store.unchangedDevices(ctx, tenant)
	if err != nil {
		err = fmt.Errorf("reading unchanged devices: %w", err)
		return nil, err
	}
	return devices, nil
}

// inTx runs fn in one transaction, committing it when fn succeeds and
// rolling it back when fn fails or panics. quarry's Tx commits it, so an
// unanswered COMMIT is quarry.ErrCommitUnknown whichever layer wrote last.
func (f *Fleet) inTx(ctx context.Context, fn func(ctx context.Context, tx txn) error) (err error) {
	tx, err := f.store.begin(ctx)
	if err != nil {
		err = fmt.Errorf("beginning a transaction: %w", err)
		return err
	}
	// A rollback after the commit does nothing, so this one settles only a
	// transaction fn failed or panicked in, whether or not ctx is done, and
	// the connection goes back to the pool clean.
	defer func() {
		rollbackErr := tx.quarry.Rollback(context.WithoutCancel(ctx))
		err = errors.Join(err, rollbackErr)
	}()
	err = fn(ctx, tx)
	if err != nil {
		return err
	}
	err = tx.quarry.Commit(ctx)
	return err
}

// tenantOf is the tenant sqlc's queries are held to. quarry's scope holds
// quarry's statements to their tenant itself; a fixed query names it in
// its WHERE clause, so a scope without one is refused as quarry refuses it.
func tenantOf(scope quarry.Scope) (string, error) {
	if scope.Tenant == "" {
		return "", quarry.ErrTenantRequired
	}
	return scope.Tenant, nil
}
