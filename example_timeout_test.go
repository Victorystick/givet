package givet_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/victorystick/givet"
)

type (
	Article         struct{ Title string }
	Recommendations []string
	Page            struct {
		Title string
		Recs  Recommendations // empty if they didn't arrive in time
	}
)

// withTimeout bounds a provider's own work. The clock starts when the node
// is called, after its inputs have finished.
func withTimeout[In, R any](d time.Duration, f func(context.Context, In) (R, error)) func(context.Context, In) (R, error) {
	return func(ctx context.Context, in In) (R, error) {
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return f(ctx, in)
	}
}

// sleep pretends to do I/O that takes d, and gives up when ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A slow, optional node gets its own timeout, and the page uses Try so it
// renders without it.
func Example_timeouts() {
	reg := givet.NewRegistry()
	givet.Provide(reg, func(ctx context.Context, _ struct{}) (Article, error) {
		return Article{Title: "Givet"}, sleep(ctx, 10*time.Millisecond)
	})
	givet.Provide(reg, withTimeout(50*time.Millisecond,
		func(ctx context.Context, _ struct{}) (Recommendations, error) {
			if err := sleep(ctx, time.Second); err != nil { // too slow
				return nil, err
			}
			return Recommendations{"never shown"}, nil
		}))
	givet.Provide(reg, func(_ context.Context, in struct {
		A    Article
		Recs givet.Try[Recommendations]
	}) (Page, error) {
		recs, err := in.Recs.Get()
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Println("recommendations timed out")
		}
		return Page{Title: in.A.Title, Recs: recs}, nil
	})

	// The request as a whole gets a deadline too, which bounds every node.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var page Page
	start := time.Now()
	if err := givet.Run(ctx, reg, givet.Into(&page)); err != nil {
		panic(err)
	}
	fmt.Printf("%q with %d recommendations, within 200ms: %v\n",
		page.Title, len(page.Recs), time.Since(start) < 200*time.Millisecond)

	// Output:
	// recommendations timed out
	// "Givet" with 0 recommendations, within 200ms: true
}
