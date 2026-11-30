package givet

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLabelOnOutputError(t *testing.T) {
	boom := errors.New("boom")
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (User, error) { return User{}, boom })
	Provide(reg, func(context.Context, none) (Flags, error) { return Flags{}, nil })

	var u User
	var n int
	var f Flags
	err := Run(context.Background(), reg,
		Label("user", Into(&u)),
		Label("name", Out(&n, func(_ context.Context, in struct{ U User }) (int, error) {
			return len(in.U.Name), nil
		})),
		Label("flags", Into(&f)),
	)

	failed := map[string]*OutputError{}
	for _, e := range err.(interface{ Unwrap() []error }).Unwrap() {
		var oe *OutputError
		if !errors.As(e, &oe) {
			t.Fatalf("%v is not an *OutputError", e)
		}
		failed[oe.Label] = oe
	}
	if len(failed) != 2 || failed["user"] == nil || failed["name"] == nil {
		t.Fatalf("failed outputs = %v, want user and name", failed)
	}
	if failed["user"].Target != &u || !errors.Is(failed["user"], boom) {
		t.Errorf("user: %+v, want target &u and boom", failed["user"])
	}
	if got, want := failed["user"].Error(), `output "user" (*givet.User): dependency givet.User: boom`; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
}

func TestUnlabeledOutputError(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (User, error) { return User{}, errors.New("boom") })

	var u User
	err := Run(context.Background(), reg, Into(&u))
	var oe *OutputError
	if !errors.As(err, &oe) || oe.Label != "" {
		t.Fatalf("err = %v, want an unlabeled *OutputError", err)
	}
	if got, want := oe.Error(), "output *givet.User: dependency givet.User: boom"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
}

func TestNestedLabelsOutermostApplies(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (User, error) { return User{}, errors.New("boom") })

	var u User
	err := Run(context.Background(), reg, Label("outer", Label("inner", Into(&u))))
	var oe *OutputError
	if !errors.As(err, &oe) || oe.Label != "outer" {
		t.Errorf("err = %v, want label outer", err)
	}
}

// Misused labels are configuration errors: Run reports them and starts
// nothing.
func TestLabelMisuse(t *testing.T) {
	var called atomic.Bool
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (User, error) {
		called.Store(true)
		return User{}, nil
	})
	Provide(reg, func(context.Context, none) (Flags, error) {
		called.Store(true)
		return Flags{}, nil
	})

	var u User
	var f Flags
	tests := []struct {
		name string
		opts []RunOption
		want string
	}{
		{"duplicate", []RunOption{Label("x", Into(&u)), Label("x", Into(&f))}, `label "x" is on more than one output`},
		{"empty", []RunOption{Label("", Into(&u))}, "empty output label"},
		{"no output", []RunOption{Into(&u), Label("s", Seed(Session("s")))}, `label "s" labels no output`},
	}
	for _, tt := range tests {
		err := Run(context.Background(), reg, tt.opts...)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
		var oe *OutputError
		if errors.As(err, &oe) {
			t.Errorf("%s: got an *OutputError, want a configuration error", tt.name)
		}
	}
	if called.Load() {
		t.Error("a provider was called despite a configuration error")
	}
}

// Configuration errors about outputs name their labels.
func TestLabelsInConfigErrors(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (User, error) { return User{}, nil })

	var resp struct{ U User }
	err := Run(context.Background(), reg, Label("a", Into(&resp.U)), Label("b", Into(&resp.U)))
	if want := `output targets "a" (*givet.User) and "b" (*givet.User) overlap`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("overlap: err = %v, want %q", err, want)
	}

	var p Perms
	err = Run(context.Background(), reg, Label("perms", Into(&p)))
	if want := `needed by Into[givet.Perms] "perms"`; !errors.Is(err, ErrNoProvider) || !strings.Contains(err.Error(), want) {
		t.Errorf("missing provider: err = %v, want %q", err, want)
	}
}
