package errcontract

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorOfCarriesItsDefinition(t *testing.T) {
	def := CodeDef{
		Code: "E9001", HTTPStatus: 409, Class: ClassPermanent, UserFacing: true,
		Message: "order state changed", Sentinel: ErrConflictSentinel, Package: "orders",
	}
	coded := ErrorOf(def)
	cause := errors.New("row 42 holds a private value")
	tests := []struct {
		name string
		err  error
	}{
		{"bare", coded},
		{"wrapped", fmt.Errorf("saving order 42: %w", coded)},
		{"wrapped beside its cause", fmt.Errorf("%w: %w", coded, cause)},
		{"joined after its cause", errors.Join(cause, coded)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var carrier interface {
				Coder
				HTTPStatuser
				Classifier
				UserFacer
				Messager
				Definer
			}
			if !errors.As(tt.err, &carrier) {
				t.Fatalf("%v does not satisfy every interface", tt.err)
			}
			got := CodeDef{
				Code: carrier.ErrorCode(), HTTPStatus: carrier.ErrorHTTPStatus(),
				Class: carrier.ErrorClass(), UserFacing: carrier.IsErrorUserFacing(),
				Message: carrier.ErrorMessage(), Sentinel: ErrConflictSentinel, Package: "orders",
			}
			if got != def {
				t.Errorf("the accessors give %+v, want %+v", got, def)
			}
			gotDef := carrier.ErrorCodeDef()
			if gotDef != def {
				t.Errorf("ErrorCodeDef() = %+v, want %+v", gotDef, def)
			}
			if !errors.Is(tt.err, ErrConflictSentinel) {
				t.Errorf("%v does not match the sentinel of its definition", tt.err)
			}
		})
	}
}

func TestErrorOfText(t *testing.T) {
	tests := []struct {
		name string
		def  CodeDef
		want string
	}{
		{"code and message", CodeDef{Code: "E9001", Message: "gone"}, "[E9001] gone"},
		{"code alone", CodeDef{Code: "E9001"}, "E9001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ErrorOf(tt.def)
			got := err.Error()
			if got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorOfMatchesByCode(t *testing.T) {
	notFound := CodeDef{Code: "E9001", Message: "gone", Sentinel: ErrNotFoundSentinel}
	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"another error with the code", ErrorOf(notFound), ErrorOf(notFound), true},
		{"the code with another message", ErrorOf(notFound), ErrorOf(CodeDef{Code: "E9001"}), true},
		{"wrapped", fmt.Errorf("reading order 42: %w", ErrorOf(notFound)), ErrorOf(notFound), true},
		{"another code", ErrorOf(notFound), ErrorOf(CodeDef{Code: "E9002"}), false},
		{"no code on either", ErrorOf(CodeDef{}), ErrorOf(CodeDef{}), false},
		{"its sentinel", ErrorOf(notFound), ErrNotFoundSentinel, true},
		{"another sentinel", ErrorOf(notFound), ErrConflictSentinel, false},
		{"no sentinel", ErrorOf(CodeDef{Code: "E9001"}), ErrNotFoundSentinel, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := errors.Is(tt.err, tt.target)
			if got != tt.want {
				t.Errorf("errors.Is(%v, %v) = %t, want %t", tt.err, tt.target, got, tt.want)
			}
		})
	}
}

func TestErrorOfWithoutAClassIsUnknown(t *testing.T) {
	err := ErrorOf(CodeDef{Code: "E9001"})
	var classifier Classifier
	if !errors.As(err, &classifier) {
		t.Fatalf("%v carries no class", err)
	}
	got := classifier.ErrorClass()
	if got != ClassUnknown {
		t.Errorf("ErrorClass() = %q, want %q", got, ClassUnknown)
	}
}

func TestErrorOfHasAStatusAResponseCanCarry(t *testing.T) {
	tests := []struct{ defined, want int }{
		{0, 500}, {99, 500}, {600, 500}, {-1, 500},
		{100, 100}, {404, 404}, {599, 599},
	}
	for _, tt := range tests {
		err := ErrorOf(CodeDef{Code: "E9001", HTTPStatus: tt.defined})
		var statuser HTTPStatuser
		if !errors.As(err, &statuser) {
			t.Fatalf("%v carries no HTTP status", err)
		}
		got := statuser.ErrorHTTPStatus()
		if got != tt.want {
			t.Errorf("a definition with status %d gives %d, want %d", tt.defined, got, tt.want)
		}
	}
}

func TestSentinelsMatchOnlyThemselves(t *testing.T) {
	sentinels := []error{
		ErrNotFoundSentinel, ErrUnauthorizedSentinel, ErrForbiddenSentinel, ErrConflictSentinel,
		ErrRateLimitedSentinel, ErrValidationSentinel, ErrTimeoutSentinel, ErrUnavailableSentinel,
		ErrDependencySentinel, ErrImmutableSentinel, ErrInvalidTransitionSentinel,
	}
	for i, sentinel := range sentinels {
		err := ErrorOf(CodeDef{Code: "E9001", Sentinel: sentinel})
		for j, target := range sentinels {
			got := errors.Is(err, target)
			want := i == j
			if got != want {
				t.Errorf("an error of %v: errors.Is(err, %v) = %t, want %t", sentinel, target, got, want)
			}
		}
	}
}

func TestCodeDefIsZeroWithoutACode(t *testing.T) {
	tests := []struct {
		name string
		def  CodeDef
		want bool
	}{
		{"zero value", CodeDef{}, true},
		{"message alone", CodeDef{Message: "gone"}, true},
		{"code", CodeDef{Code: "E9001"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.def.IsZero()
			if got != tt.want {
				t.Errorf("IsZero() = %t, want %t", got, tt.want)
			}
		})
	}
}
