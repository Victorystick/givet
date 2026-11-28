package givet_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/victorystick/givet"
)

type (
	SessionID string
	User      struct{ ID, Name string }
	Perms     []string
	Greeting  string
)

// profileResp is unexported: a private node only this package can depend on.
type profileResp struct{ Bio string }

func newRegistry() *givet.Registry {
	reg := givet.NewRegistry()

	// Every request seeds its session.
	givet.DeclareSeed[SessionID](reg)

	givet.Provide(reg, func(ctx context.Context, in struct{ S SessionID }) (User, error) {
		time.Sleep(10 * time.Millisecond) // pretend DB lookup
		return User{ID: "u1", Name: "Ada (" + string(in.S) + ")"}, nil
	})

	// No inputs: starts as soon as the request does, alongside User.
	givet.Provide(reg, func(ctx context.Context, _ struct{}) (profileResp, error) {
		time.Sleep(10 * time.Millisecond) // pretend HTTP call
		return profileResp{Bio: "Wrote the first program."}, nil
	})

	givet.Provide(reg, func(ctx context.Context, in struct{ U User }) (Perms, error) {
		return Perms{in.U.ID + ":read"}, nil
	})

	givet.Provide(reg, func(ctx context.Context, in struct {
		U User
		P profileResp
	}) (Greeting, error) {
		return Greeting(fmt.Sprintf("Hi %s! %s", in.U.Name, in.P.Bio)), nil
	})

	if err := reg.Validate(); err != nil {
		panic(err)
	}
	return reg
}

func Example_httpHandler() {
	reg := newRegistry()

	handler := func(w http.ResponseWriter, r *http.Request) {
		var resp struct {
			User     User
			Perms    Perms
			Greeting Greeting
		}
		err := givet.Run(r.Context(), reg,
			givet.Seed(SessionID(r.Header.Get("X-Session"))),
			givet.Into(&resp.User),
			givet.Into(&resp.Perms),
			givet.Into(&resp.Greeting),
		)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(resp)
	}

	srv := httptest.NewServer(http.HandlerFunc(handler))
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header.Set("X-Session", "s42")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	fmt.Print(string(body))

	// Output:
	// {"User":{"ID":"u1","Name":"Ada (s42)"},"Perms":["u1:read"],"Greeting":"Hi Ada (s42)! Wrote the first program."}
}

// In a test, clone the application's registry and replace the nodes that
// call out to other services with fakes.
func Example_replaceInTests() {
	reg := newRegistry().Clone() // newRegistry has already validated it
	givet.Replace(reg, func(ctx context.Context, in struct{ S SessionID }) (User, error) {
		return User{ID: "test", Name: "Test User"}, nil
	})
	givet.Replace(reg, func(ctx context.Context, _ struct{}) (profileResp, error) {
		return profileResp{Bio: "A fake bio."}, nil
	})

	var g Greeting
	if err := givet.Run(context.Background(), reg, givet.Seed(SessionID("s1")), givet.Into(&g)); err != nil {
		panic(err)
	}
	fmt.Println(g)
	// Output:
	// Hi Test User! A fake bio.
}
