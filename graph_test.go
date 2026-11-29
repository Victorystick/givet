package givet

import (
	"context"
	"reflect"
	"testing"
)

type (
	gSession string
	gUser    string
	gAvatar  string
	gFlags   int
	gPage    string
	gOther   int
	gMissing int
)

func graphRegistry() *Registry {
	reg := NewRegistry()
	DeclareSeed[gSession](reg)
	Provide(reg, func(_ context.Context, in struct{ S gSession }) (gUser, error) { return "", nil })
	Provide(reg, func(_ context.Context, in struct{ U gUser }) (gAvatar, error) { return "", nil })
	Provide(reg, func(_ context.Context, _ none) (gFlags, error) { return 0, nil })
	Provide(reg, func(_ context.Context, in struct {
		U gUser
		A Try[gAvatar]
		F Lazy[gFlags]
	}) (gPage, error) {
		return "", nil
	})
	Provide(reg, func(_ context.Context, in struct{ M gMissing }) (gOther, error) { return 0, nil })
	return reg
}

func TestGraph(t *testing.T) {
	g := graphRegistry().Graph()

	var names []string
	for _, n := range g.Nodes {
		names = append(names, n.Name)
	}
	want := []string{"givet.gAvatar", "givet.gFlags", "givet.gMissing", "givet.gOther", "givet.gPage", "givet.gSession", "givet.gUser"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("nodes = %v\nwant %v", names, want)
	}
	for _, n := range g.Nodes {
		if n.Seed != (n.Name == "givet.gSession") || n.Missing != (n.Name == "givet.gMissing") {
			t.Errorf("%s: Seed = %v, Missing = %v", n.Name, n.Seed, n.Missing)
		}
	}

	type edge struct{ node, input, kind string }
	var edges []edge
	for _, e := range g.Edges {
		edges = append(edges, edge{e.Node.String(), e.Input.String(), e.Kind.String()})
	}
	wantEdges := []edge{
		{"givet.gAvatar", "givet.gUser", "plain"},
		{"givet.gOther", "givet.gMissing", "plain"},
		{"givet.gPage", "givet.gAvatar", "try"},
		{"givet.gPage", "givet.gFlags", "lazy"},
		{"givet.gPage", "givet.gUser", "plain"},
		{"givet.gUser", "givet.gSession", "plain"},
	}
	if !reflect.DeepEqual(edges, wantEdges) {
		t.Errorf("edges = %v\nwant %v", edges, wantEdges)
	}
}

func TestGraphMermaid(t *testing.T) {
	got := graphRegistry().Graph().Mermaid()
	want := `flowchart LR
    givet_gAvatar["givet.gAvatar"]
    givet_gFlags["givet.gFlags"]
    givet_gMissing["givet.gMissing (missing)"]:::missing
    givet_gOther["givet.gOther"]
    givet_gPage["givet.gPage"]
    givet_gSession(["givet.gSession"]):::seed
    givet_gUser["givet.gUser"]
    givet_gUser --> givet_gAvatar
    givet_gMissing --> givet_gOther
    givet_gAvatar -->|try| givet_gPage
    givet_gFlags -.->|lazy| givet_gPage
    givet_gUser --> givet_gPage
    givet_gSession --> givet_gUser
    classDef seed stroke-dasharray: 4 2
    classDef missing stroke:#d33,stroke-width:2px
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Node IDs come from names, made unique when two names differ only in
// punctuation, so adding a node doesn't renumber the others.
func TestMermaidIDs(t *testing.T) {
	ids := mermaidIDs([]GraphNode{
		{Name: "a.B", Type: reflect.TypeFor[int]()},
		{Name: "a_B", Type: reflect.TypeFor[string]()},
		{Name: "[]a.B", Type: reflect.TypeFor[bool]()},
	})
	want := map[reflect.Type]string{
		reflect.TypeFor[int]():    "a_B",
		reflect.TypeFor[string](): "a_B_2",
		reflect.TypeFor[bool]():   "__a_B",
	}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}
}

func TestSubgraph(t *testing.T) {
	g := graphRegistry().Graph().Subgraph(reflect.TypeFor[gAvatar]())
	var names []string
	for _, n := range g.Nodes {
		names = append(names, n.Name)
	}
	if want := []string{"givet.gAvatar", "givet.gSession", "givet.gUser"}; !reflect.DeepEqual(names, want) {
		t.Errorf("nodes = %v, want %v", names, want)
	}
	if len(g.Edges) != 2 {
		t.Errorf("edges = %v, want Avatar <- User <- Session", g.Edges)
	}

	// Lazy edges are followed too: a lazy input may still be fetched.
	g = graphRegistry().Graph().Subgraph(reflect.TypeFor[gPage]())
	if len(g.Nodes) != 5 || len(g.Edges) != 5 {
		t.Errorf("Page subgraph has %d nodes and %d edges, want 5 and 5", len(g.Nodes), len(g.Edges))
	}
}

func TestGraphDoesNotFreeze(t *testing.T) {
	reg := graphRegistry()
	reg.Graph()
	Provide(reg, func(_ context.Context, _ none) (gMissing, error) { return 0, nil }) // mustn't panic
	for _, n := range reg.Graph().Nodes {
		if n.Missing {
			t.Errorf("%s still missing after providing it", n.Name)
		}
	}
}

func TestMermaidLabelEscapesQuotes(t *testing.T) {
	if got := mermaidLabel(`a"b`); got != `"a#quot;b"` {
		t.Errorf("got %s", got)
	}
}
