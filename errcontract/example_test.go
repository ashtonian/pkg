package errcontract_test

import (
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/errcontract"
)

// CodeOutOfStock is one failure of the orders package.
//
//nolint:gochecknoglobals // a package's codes are its variables
var CodeOutOfStock = errcontract.CodeDef{
	Code: "E4001", HTTPStatus: 409, Class: errcontract.ClassPermanent,
	UserFacing: true, Message: "out of stock", Package: "orders",
	Sentinel: errcontract.ErrConflictSentinel,
}

// ErrOutOfStock is the error the orders package returns for it.
var ErrOutOfStock = errcontract.ErrorOf(CodeOutOfStock)

func Example() {
	err := fmt.Errorf("adding item 42: %w", ErrOutOfStock)
	fmt.Println(err)
	fmt.Println("out of stock:", errors.Is(err, ErrOutOfStock))
	fmt.Println("conflict:", errors.Is(err, errcontract.ErrConflictSentinel))

	var statuser errcontract.HTTPStatuser
	if errors.As(err, &statuser) {
		fmt.Println("status:", statuser.ErrorHTTPStatus())
	}
	// Output:
	// adding item 42: [E4001] out of stock
	// out of stock: true
	// conflict: true
	// status: 409
}

func ExampleDefiner() {
	err := fmt.Errorf("reading row 42 of a private table: %w", ErrOutOfStock)

	// The text of err may hold anything the caller wrapped. The definition's
	// message is the same for every occurrence of the code.
	var definer errcontract.Definer
	if errors.As(err, &definer) {
		def := definer.ErrorCodeDef()
		fmt.Println(def.Code, def.Message)
	}
	// Output:
	// E4001 out of stock
}

func ExampleClassifier() {
	codeBusy := errcontract.CodeDef{
		Code: "E4002", HTTPStatus: 503, Class: errcontract.ClassTransient, Message: "busy",
	}
	err := errcontract.ErrorOf(codeBusy)

	var classifier errcontract.Classifier
	if errors.As(err, &classifier) {
		retry := classifier.ErrorClass() == errcontract.ClassTransient
		fmt.Println("retry:", retry)
	}
	// Output:
	// retry: true
}

// catalog is a Store that a program fills when it starts.
type catalog map[string]errcontract.CodeDef

func (c catalog) Register(def errcontract.CodeDef) {
	existing, found := c[def.Code]
	if found {
		err := fmt.Errorf("packages %s and %s both define code %s", existing.Package, def.Package, def.Code)
		panic(err)
	}
	if def.IsZero() || !def.HasHTTPStatus() {
		err := fmt.Errorf("package %s defines code %q with status %d", def.Package, def.Code, def.HTTPStatus)
		panic(err)
	}
	c[def.Code] = def
}

func (c catalog) Lookup(code string) (errcontract.CodeDef, bool) {
	def, found := c[code]
	return def, found
}

func (c catalog) All() []errcontract.CodeDef {
	defs := make([]errcontract.CodeDef, 0, len(c))
	for _, def := range c {
		defs = append(defs, def)
	}
	return defs
}

func ExampleStore() {
	var store errcontract.Store = catalog{}
	store.Register(CodeOutOfStock)

	// A response from another service has the code and not the error.
	def, found := store.Lookup("E4001")
	fmt.Println(found, def.HTTPStatus, def.Message)
	// Output:
	// true 409 out of stock
}
