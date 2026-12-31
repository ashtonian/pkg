# github.com/ashtonian/pkg/errcontract

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/errcontract.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/errcontract) · [Changelog](CHANGELOG.md)

`errcontract` holds the types that Go packages share to give their errors
codes. A library declares its codes with it, and a service that uses several
such libraries turns any of their errors into a response in one place.

- **A code is plain data.** `CodeDef` holds the code, its HTTP status, whether
  a retry can help, its fixed text and whether users may see an error's text.
- **Errors match by code.** `errors.Is` finds a code anywhere in a chain,
  whoever made the error.
- **Shared categories.** Eleven sentinels, such as `ErrNotFoundSentinel`, let a
  caller check for a kind of failure without knowing which package failed.
- **No dependencies and no state.** The module requires nothing but the
  standard library, so a library can depend on it at no cost to its users.

It has no HTTP handler and no error type with details, and it declares
`APIError` and `Store` without implementing them: those belong to the
application.

Requires Go 1.27 or later. The module is pre-1.0: a minor version may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/errcontract
```

## Quick start

A package declares a code and the error it returns for it. The sentinel puts the
code in a category that callers of any package can check:

```go
var CodeOutOfStock = errcontract.CodeDef{
	Code: "E4001", HTTPStatus: 409, Class: errcontract.ClassPermanent,
	UserFacing: true, Message: "out of stock", Package: "orders",
	Sentinel: errcontract.ErrConflictSentinel,
}

// ErrOutOfStock is the error the orders package returns for it.
var ErrOutOfStock = errcontract.ErrorOf(CodeOutOfStock)
```

A caller checks for the error, for its category, or for any error that has an
HTTP status:

```go
err := fmt.Errorf("adding item 42: %w", ErrOutOfStock)
fmt.Println(err)
fmt.Println("out of stock:", errors.Is(err, ErrOutOfStock))
fmt.Println("conflict:", errors.Is(err, errcontract.ErrConflictSentinel))

var statuser errcontract.HTTPStatuser
if errors.As(err, &statuser) {
	fmt.Println("status:", statuser.ErrorHTTPStatus())
}
```

```text
adding item 42: [E4001] out of stock
out of stock: true
conflict: true
status: 409
```

## Usage

### Decide on a retry

```go
var classifier errcontract.Classifier
if errors.As(err, &classifier) {
	retry := classifier.ErrorClass() == errcontract.ClassTransient
	fmt.Println("retry:", retry)
}
```

A definition without a class gives `ClassUnknown`.

### Show a code's fixed text

The text of an error may hold whatever its callers wrapped. `Definer` gives the
definition, whose `Message` is the same for every occurrence:

```go
var definer errcontract.Definer
if errors.As(err, &definer) {
	def := definer.ErrorCodeDef()
	fmt.Println(def.Code, def.Message)
}
```

### Keep a catalog of codes

A program that receives codes as text, in another service's response for
example, looks them up in a `Store` that it fills when it starts:

```go
var store errcontract.Store = catalog{}
store.Register(CodeOutOfStock)

// A response from another service has the code and not the error.
def, found := store.Lookup("E4001")
fmt.Println(found, def.HTTPStatus, def.Message)
```

`catalog` is a map of a few lines in [`example_test.go`](example_test.go).

### Choose a code

One code means one thing in a program, and clients match on it once it is
released.

- **Take a block of numbers** that no other package in your programs uses, and
  never give a retired code another meaning.
- **[Quarry](https://github.com/ashtonian/quarry) uses codes of this form** from
  `E2061`, listed in its
  [error code reference](https://github.com/ashtonian/quarry/blob/main/docs/reference/error-codes.md).

## Configuration

The module has no settings. What a `CodeDef` leaves out has these defaults in
the errors `ErrorOf` makes:

| Field | Type | Default | Description |
|---|---|---|---|
| `Code` | `string` | empty | An empty code matches no other error |
| `HTTPStatus` | `int` | `500` | Also used for a status outside 100 to 599 |
| `Class` | `Class` | `ClassUnknown` | `ClassPermanent`, `ClassTransient` or `ClassUnknown` |
| `UserFacing` | `bool` | `false` | Whether the text of an error with this code may be shown to users |
| `Message` | `string` | empty | The error's text is then the code alone |
| `Sentinel` | `error` | `nil` | An error that `errors.Is` also matches |
| `Package` | `string` | empty | The package that owns the code, for the report of a duplicate |

## Operations

The package does no I/O, starts no goroutines and has no metrics.

- **`errors.Is` does not match an error with the same code.** One of the two
  codes is empty, or the error was wrapped with `%v` instead of `%w`.
- **`errors.Is` does not match a sentinel.** The definition has no `Sentinel`,
  or it has one of another package: only the variables of this module are
  shared.
- **An error answers 500.** Its definition has no `HTTPStatus`, or one that no
  response can have. `CodeDef.HasHTTPStatus` reports it.

## Security

The text of an error that wraps a coded one can hold anything, such as a query
or a file name. Show users an error's text only when `IsErrorUserFacing`
returns true, and the fixed text of the definition otherwise.

## Dependencies

The Go standard library. The tests use nothing else.

## Build and test

```bash
make test-errcontract errcontract-release-check
```

[CONTRIBUTING.md](../CONTRIBUTING.md) covers the rest of the development loop.

## Code map

| File | Responsibility |
|---|---|
| `errcontract.go` | `CodeDef`, `Class`, the interfaces, `ErrorOf` and the sentinels |
| `example_test.go` | The examples on pkg.go.dev and in this README |
| `errcontract_test.go` | What `ErrorOf` matches, and its defaults |

## License

[MIT](LICENSE).
