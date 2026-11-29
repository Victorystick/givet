package givet

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Graph describes a registry: its nodes and the edges between them. It's
// plain data, for documentation, code review and tooling. Mermaid renders
// it as a diagram; other formats can be written from its fields.
type Graph struct {
	Nodes []GraphNode // sorted by Name
	Edges []GraphEdge // sorted by Node, then by Input
}

// GraphNode is a type in the graph.
type GraphNode struct {
	Name string // the type's name, such as "petclinic.Pet"
	Type reflect.Type
	// Seed is true for a type declared with DeclareSeed, supplied by each
	// run rather than by a provider.
	Seed bool
	// Missing is true for a type some provider depends on that has neither
	// a provider nor a seed declaration. Validate reports these.
	Missing bool
}

// GraphEdge says that Node's provider has Input as an input.
type GraphEdge struct {
	Node  reflect.Type // the type whose provider has the input
	Input reflect.Type // the type it depends on
	Kind  EdgeKind
}

// EdgeKind is how a provider takes an input.
type EdgeKind int

const (
	PlainEdge EdgeKind = iota // a T field
	TryEdge                   // a Try[T] field
	LazyEdge                  // a Lazy[T] field
)

func (k EdgeKind) String() string {
	switch k {
	case PlainEdge:
		return "plain"
	case TryEdge:
		return "try"
	case LazyEdge:
		return "lazy"
	}
	return fmt.Sprintf("EdgeKind(%d)", int(k))
}

// Graph returns the registry's nodes and edges: every provided type, every
// declared seed, and every missing dependency. Out outputs belong to a run,
// not the registry, so they aren't included.
func (reg *Registry) Graph() Graph {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	nodes := map[reflect.Type]*GraphNode{}
	add := func(t reflect.Type) *GraphNode {
		if n := nodes[t]; n != nil {
			return n
		}
		n := &GraphNode{Name: t.String(), Type: t}
		nodes[t] = n
		return n
	}

	var g Graph
	for t := range reg.seeds {
		add(t).Seed = true
	}
	for t, sp := range reg.providers {
		add(t)
		for _, d := range sp.deps {
			if reg.providers[d.typ] == nil && !reg.seeds[d.typ] {
				add(d.typ).Missing = true
			}
			g.Edges = append(g.Edges, GraphEdge{Node: t, Input: d.typ, Kind: edgeKind(d.kind)})
		}
	}
	for _, n := range nodes {
		g.Nodes = append(g.Nodes, *n)
	}
	g.sort()
	return g
}

func edgeKind(k depKind) EdgeKind {
	switch k {
	case lazyDep:
		return LazyEdge
	case tryDep:
		return TryEdge
	}
	return PlainEdge
}

func (g *Graph) sort() {
	sort.Slice(g.Nodes, func(i, j int) bool { return g.Nodes[i].Name < g.Nodes[j].Name })
	sort.Slice(g.Edges, func(i, j int) bool {
		a, b := g.Edges[i], g.Edges[j]
		if a.Node != b.Node {
			return a.Node.String() < b.Node.String()
		}
		return a.Input.String() < b.Input.String()
	})
}

// Subgraph returns the part of g that the given types need: the types
// themselves and everything they depend on, following every edge, lazy
// ones included. Use it to show what one endpoint's response depends on.
func (g Graph) Subgraph(roots ...reflect.Type) Graph {
	inputs := map[reflect.Type][]GraphEdge{}
	for _, e := range g.Edges {
		inputs[e.Node] = append(inputs[e.Node], e)
	}
	keep := map[reflect.Type]bool{}
	var visit func(t reflect.Type)
	visit = func(t reflect.Type) {
		if keep[t] {
			return
		}
		keep[t] = true
		for _, e := range inputs[t] {
			visit(e.Input)
		}
	}
	for _, t := range roots {
		visit(t)
	}

	var sub Graph
	for _, n := range g.Nodes {
		if keep[n.Type] {
			sub.Nodes = append(sub.Nodes, n)
		}
	}
	for _, e := range g.Edges {
		if keep[e.Node] {
			sub.Edges = append(sub.Edges, e)
		}
	}
	return sub
}

// Mermaid renders g as a Mermaid flowchart, which GitHub, GitLab and many
// documentation tools display as a diagram:
//
//	```mermaid
//	<the output>
//	```
//
// Arrows point from an input to the node that uses it. A Try input is
// labeled "try", a Lazy input is dotted and labeled "lazy", seeds are
// rounded, and missing types are marked.
func (g Graph) Mermaid() string {
	var b strings.Builder
	b.WriteString("flowchart LR\n")
	ids := mermaidIDs(g.Nodes)
	for _, n := range g.Nodes {
		id := ids[n.Type]
		label := mermaidLabel(n.Name)
		switch {
		case n.Seed:
			fmt.Fprintf(&b, "    %s([%s]):::seed\n", id, label)
		case n.Missing:
			fmt.Fprintf(&b, "    %s[%s]:::missing\n", id, mermaidLabel(n.Name+" (missing)"))
		default:
			fmt.Fprintf(&b, "    %s[%s]\n", id, label)
		}
	}
	for _, e := range g.Edges {
		from, to := ids[e.Input], ids[e.Node]
		if from == "" || to == "" {
			continue // an edge to a node not in g; possible for hand-built graphs
		}
		switch e.Kind {
		case TryEdge:
			fmt.Fprintf(&b, "    %s -->|try| %s\n", from, to)
		case LazyEdge:
			fmt.Fprintf(&b, "    %s -.->|lazy| %s\n", from, to)
		default:
			fmt.Fprintf(&b, "    %s --> %s\n", from, to)
		}
	}
	b.WriteString("    classDef seed stroke-dasharray: 4 2\n")
	b.WriteString("    classDef missing stroke:#d33,stroke-width:2px\n")
	return b.String()
}

// mermaidIDs gives each node an ID made from its name, rather than its
// position, so that adding a node to a graph doesn't renumber the others
// and diffs of a rendered diagram stay small.
func mermaidIDs(nodes []GraphNode) map[reflect.Type]string {
	ids := map[reflect.Type]string{}
	used := map[string]bool{}
	for _, n := range nodes {
		base := strings.Map(func(r rune) rune {
			if r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
				return r
			}
			return '_'
		}, n.Name)
		id := base
		for i := 2; used[id]; i++ {
			id = fmt.Sprintf("%s_%d", base, i) // names that differ only in punctuation
		}
		used[id] = true
		ids[n.Type] = id
	}
	return ids
}

// mermaidLabel quotes s as a Mermaid node label. Quoting lets type names
// contain brackets and dots; a double quote is written as an entity.
func mermaidLabel(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, "#quot;") + `"`
}
