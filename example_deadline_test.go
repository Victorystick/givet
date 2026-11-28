package givet_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/victorystick/givet"
)

type (
	// RequestStart is when the request arrived. Nodes derive their
	// deadlines from it, so a deadline holds however late a node starts.
	RequestStart    time.Time
	Article         struct{ ID, Title string }
	Recommendations []string
	Page            struct {
		Title string
		Recs  Recommendations // empty if they weren't ready in time
	}
)

// sleep pretends to do I/O that takes d, and gives up when ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Recommendations depend on the article, so they start late. They must be
// ready 50ms into the request, or the page goes without them.
func Example_deadlines() {
	reg := givet.NewRegistry()
	givet.DeclareSeed[RequestStart](reg)

	givet.Provide(reg, func(ctx context.Context, _ struct{}) (Article, error) {
		return Article{ID: "a1", Title: "Givet"}, sleep(ctx, 20*time.Millisecond)
	})
	givet.Provide(reg, func(ctx context.Context, in struct {
		Start   RequestStart
		Article Article
	}) (Recommendations, error) {
		// Measured from the start of the request, not from when this node
		// was called; that was 20ms in, once Article was ready.
		ctx, cancel := context.WithDeadline(ctx, time.Time(in.Start).Add(50*time.Millisecond))
		defer cancel()
		if err := sleep(ctx, time.Second); err != nil { // too slow
			return nil, err
		}
		return Recommendations{"never shown"}, nil
	})
	givet.Provide(reg, func(_ context.Context, in struct {
		Article Article
		Recs    givet.Try[Recommendations] // optional: the page renders without it
	}) (Page, error) {
		recs, err := in.Recs.Get()
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Println("recommendations missed their deadline")
		}
		return Page{Title: in.Article.Title, Recs: recs}, nil
	})

	// The request's own deadline bounds every node. In a server, set it a
	// little before the server's hard deadline, to leave time to respond.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	start := time.Now()
	var page Page
	if err := givet.Run(ctx, reg,
		givet.Seed(RequestStart(start)),
		givet.Into(&page),
	); err != nil {
		panic(err)
	}
	fmt.Printf("%q with %d recommendations, within 200ms: %v\n",
		page.Title, len(page.Recs), time.Since(start) < 200*time.Millisecond)

	// Output:
	// recommendations missed their deadline
	// "Givet" with 0 recommendations, within 200ms: true
}
