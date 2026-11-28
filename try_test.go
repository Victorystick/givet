package givet

import (
	"context"
	"errors"
	"testing"
	"time"
)

type (
	avatar  string
	gate    struct{}
	tryCycA int
	tryCycB int
)

func TestTry(t *testing.T) {
	boom := errors.New("boom")
	newReg := func(avatarErr error) *Registry {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, _ none) (avatar, error) { return "cat.png", avatarErr })
		Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{"ada"}, nil })
		return reg
	}
	greet := func(dst *string) RunOption {
		return Out(dst, func(ctx context.Context, in struct {
			U User
			A Try[avatar]
		}) (string, error) {
			a, err := in.A.Get()
			if err != nil {
				return in.U.Name + " (no avatar)", nil
			}
			return in.U.Name + " " + string(a), nil
		})
	}

	t.Run("success", func(t *testing.T) {
		var s string
		mustRun(t, newReg(nil), greet(&s))
		if s != "ada cat.png" {
			t.Errorf("s = %q", s)
		}
	})
	t.Run("failure is passed in", func(t *testing.T) {
		var s string
		mustRun(t, newReg(boom), greet(&s))
		if s != "ada (no avatar)" {
			t.Errorf("s = %q", s)
		}
	})
	t.Run("error is a DepError", func(t *testing.T) {
		var got error
		var s string
		mustRun(t, newReg(boom), Out(&s, func(ctx context.Context, in struct{ A Try[avatar] }) (string, error) {
			_, got = in.A.Get()
			return "", nil
		}))
		var de *DepError
		if !errors.Is(got, boom) || !errors.As(got, &de) || de.Type.String() != "givet.avatar" {
			t.Errorf("err = %v, want a DepError for avatar wrapping boom", got)
		}
	})
	t.Run("panic is passed in", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, _ none) (avatar, error) { panic("oops") })
		var got error
		var s string
		mustRun(t, reg, Out(&s, func(ctx context.Context, in struct{ A Try[avatar] }) (string, error) {
			_, got = in.A.Get()
			return "", nil
		}))
		var pe *PanicError
		if !errors.As(got, &pe) || pe.Value != "oops" {
			t.Errorf("err = %v, want PanicError(oops)", got)
		}
	})
	t.Run("seeded", func(t *testing.T) {
		reg := NewRegistry()
		DeclareSeed[Session](reg)
		var s string
		mustRun(t, reg, Seed(Session("42")), Out(&s, func(ctx context.Context, in struct{ S Try[Session] }) (string, error) {
			v, err := in.S.Get()
			return string(v), err
		}))
		if s != "42" {
			t.Errorf("s = %q", s)
		}
	})
}

func TestTryStartsEagerly(t *testing.T) {
	// User waits until avatar has started. If avatar only started once
	// User was done, as a Lazy would, User would time out.
	started := make(chan struct{})
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (avatar, error) {
		close(started)
		return "cat.png", nil
	})
	Provide(reg, func(ctx context.Context, _ none) (User, error) {
		select {
		case <-started:
			return User{"ada"}, nil
		case <-time.After(time.Second):
			return User{}, errors.New("avatar didn't start alongside User")
		}
	})
	var s string
	mustRun(t, reg, Out(&s, func(ctx context.Context, in struct {
		U User
		A Try[avatar]
	}) (string, error) {
		a, err := in.A.Get()
		return in.U.Name + " " + string(a), err
	}))
	if s != "ada cat.png" {
		t.Errorf("s = %q", s)
	}
}

func TestTryWaitsBeforeCall(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (avatar, error) {
		time.Sleep(20 * time.Millisecond)
		return "cat.png", nil
	})
	var s string
	mustRun(t, reg, Out(&s, func(ctx context.Context, in struct{ A Try[avatar] }) (string, error) {
		a, err := in.A.Get()
		return string(a), err
	}))
	if s != "cat.png" {
		t.Errorf("s = %q", s)
	}
}

func TestTryCancellation(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (gate, error) {
		<-ctx.Done()
		return gate{}, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var called bool
	var s string
	err := Run(ctx, reg, Out(&s, func(ctx context.Context, in struct{ G Try[gate] }) (string, error) {
		called = true
		return "", nil
	}))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", err)
	}
	if called {
		t.Error("node was called after the run was cancelled")
	}
}

func TestTryValidation(t *testing.T) {
	t.Run("missing provider", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ A Try[avatar] }) (User, error) { return User{}, nil })
		if err := reg.Validate(); !errors.Is(err, ErrNoProvider) {
			t.Errorf("err = %v, want ErrNoProvider", err)
		}
	})
	t.Run("cycle", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ B Try[tryCycB] }) (tryCycA, error) { return 0, nil })
		Provide(reg, func(ctx context.Context, in struct{ A tryCycA }) (tryCycB, error) { return 0, nil })
		if err := reg.Validate(); !errors.Is(err, ErrCycle) {
			t.Errorf("err = %v, want ErrCycle", err)
		}
	})
}

func TestTryOutsideRun(t *testing.T) {
	if _, err := (Try[avatar]{}).Get(); !errors.Is(err, ErrNotBound) {
		t.Errorf("zero Try: err = %v, want ErrNotBound", err)
	}
	if v, err := NewTry(avatar("a.png"), nil).Get(); v != "a.png" || err != nil {
		t.Errorf("NewTry value: got %q, %v", v, err)
	}
	boom := errors.New("boom")
	if _, err := NewTry(avatar(""), boom).Get(); err != boom {
		t.Errorf("NewTry error: got %v, want boom", err)
	}
}
