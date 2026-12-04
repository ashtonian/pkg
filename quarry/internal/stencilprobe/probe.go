// Package stencilprobe uses quarry's generic API for a row type the way an
// application does, so that quarry's TestStencilsPerRowType can count what
// one more row type costs: the functions the compiler stencils for it.
// Package one binds one row type and package two binds two.
package stencilprobe

import "github.com/ashtonian/pkg/quarry"

// Use binds T's resource on p and holds every generic entry point an
// application reaches for T. Each value is held as an interface, so the
// compiler emits its type's whole method set, as it does for an
// application that passes a resource or a query around.
func Use[T any](p *quarry.Provider, table string) []any {
	def := quarry.MustDefine[T](table)
	res := quarry.MustNew[T](p, table)
	held := []any{
		def,
		res,
		res.Query(),
		quarry.Of[T],
		quarry.Matching[T],
		quarry.Register[T],
		quarry.RegisterResource[T],
		quarry.RegisterResourceViews[T],
	}
	return held
}
