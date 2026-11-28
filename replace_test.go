package givet

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type (
	rFlags  string
	rUser   string
	rPage   string
	rSeed   string
	rNeeded int
)

func replaceRegistry() *Registry {
	reg := NewRegistry()
	DeclareSeed[rSeed](reg)
	Provide(reg, func(_ context.Context, _ none) (rFlags, error) { return "real", nil })
	Provide(reg, func(_ context.Context, in struct{ S rSeed }) (rUser, error) { return rUser("real " + in.S), nil })
	Provide(reg, func(_ context.Context, in struct {
		F rFlags
		U rUser
	}) (rPage, error) {
		return rPage(string(in.F) + "/" + string(in.U)), nil
	})
	return reg
}

func TestCloneAndReplace(t *testing.T) {
	reg := replaceRegistry()
	if err := reg.Validate(); err != nil { // frozen from here on
		t.Fatal(err)
	}

	test := reg.Clone()
	Replace(test, func(_ context.Context, _ none) (rFlags, error) { return "fake", nil })
	// A replacement may have other inputs than the original: this one
	// doesn't need the seed.
	Replace(test, func(_ context.Context, _ none) (rUser, error) { return "fake user", nil })

	var page rPage
	mustRun(t, test, Into(&page))
	if page != "fake/fake user" {
		t.Errorf("clone: page = %q, want both fakes", page)
	}

	// The original is unchanged.
	mustRun(t, reg, Seed(rSeed("ada")), Into(&page))
	if page != "real/real ada" {
		t.Errorf("original: page = %q, want the real providers", page)
	}
}

func TestReplaceWithError(t *testing.T) {
	test := replaceRegistry().Clone()
	boom := errors.New("flags down")
	Replace(test, func(_ context.Context, _ none) (rFlags, error) { return "", boom })
	var page rPage
	err := Run(context.Background(), test, Seed(rSeed("ada")), Into(&page))
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the replacement's error", err)
	}
}

func TestReplaceIsValidated(t *testing.T) {
	test := replaceRegistry().Clone()
	Replace(test, func(_ context.Context, _ struct{ N rNeeded }) (rFlags, error) { return "", nil })
	if err := test.Validate(); !errors.Is(err, ErrNoProvider) {
		t.Errorf("err = %v, want ErrNoProvider for the replacement's new input", err)
	}
}

func TestReplacePanics(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		f          func(reg *Registry)
	}{
		{"no provider", "no provider to replace", func(reg *Registry) {
			Replace(reg, func(_ context.Context, _ none) (rNeeded, error) { return 0, nil })
		}},
		{"seed", "declared seed", func(reg *Registry) {
			Replace(reg, func(_ context.Context, _ none) (rSeed, error) { return "", nil })
		}},
		{"frozen", "Clone it first", func(reg *Registry) {
			reg.Validate()
			Replace(reg, func(_ context.Context, _ none) (rFlags, error) { return "", nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if p := recover(); p == nil || !strings.Contains(p.(string), tc.want) {
					t.Errorf("panic = %v, want one mentioning %q", p, tc.want)
				}
			}()
			tc.f(replaceRegistry())
		})
	}
}

func TestCloneCanProvideAndDeclare(t *testing.T) {
	reg := replaceRegistry()
	reg.Validate()
	c := reg.Clone()
	Provide(c, func(_ context.Context, _ none) (rNeeded, error) { return 1, nil }) // mustn't panic
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	var n rNeeded
	if err := Run(context.Background(), reg, Into(&n)); !errors.Is(err, ErrNoProvider) {
		t.Errorf("original: err = %v, want ErrNoProvider; Provide on the clone leaked", err)
	}
}
