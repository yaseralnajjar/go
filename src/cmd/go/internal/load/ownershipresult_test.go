// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"strings"
	"testing"
)

// Only the caller selects Read. Follow type positions, including
// recursive records, without retaining methods on unrelated results.
func TestOwnershipResultGraph(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		want         bool
	}{
		{"named field", "struct{ Item l.T }", true},
		{"multiple names", "struct{ Other,Item l.T }", true},
		{"unused field", "struct{ Other l.T }", false},
		{"unexported", "struct{ item l.T }", false},
		{"embedded", "struct{ *l.T }", true},
		{"array", "[3]l.T", true},
		{"slice", "[]*l.T", true},
		{"map key", "map[l.T]int", true},
		{"map value", "map[int]l.T", true},
		{"receive", "<-chan l.T", true},
		{"send", "chan<- l.T", false},
		{"result", "func() l.T", true},
		{"argument", "func(l.T)", false},
		{"method results", "interface{ Item() (l.T, bool) }", true},
		{"embedded interface", "interface{ interface{ Item() l.T } }", true},
		{"unused method", "interface{ Other() l.T }", false},
		{"method parameter", "interface{ Item(l.T) }", false},
		{"unexported method", "interface{ item() l.T }", false},
		{"generic receiver", "*l.G[int]", true},
		{"type argument", "Pair[int,l.T]", true},
		{"recursive", "struct{Next *Result;Item l.T}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := ownershipTestFile(t)
			leaf := pkg("leaf", `type T int
func(T) Read(){}
type G[X any] struct{}
func(*G[X]) Read(){}
func(T) Write(){}`)
			bridge := pkg("bridge", `import l "leaf"
type Pair[A,B any] struct {First A; Second B}
type Result = `+tc.result+`
func Get() Result`, leaf)
			// Supply possible selectors independently of the types.
			// This is the information available before type checking.
			app := pkg("main", `import "bridge"
func main(){x:=bridge.Get();x.Next.Item.Read()}`, bridge)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, leaf: true})
			roots := leaf.Internal.OwnershipRoots
			if strings.Contains(roots, ".Read") != tc.want || strings.Contains(roots, ".Write") {
				t.Fatalf("leaf roots %q, want Read %t and no Write", roots, tc.want)
			}
		})
	}
}

func TestOwnershipResultMethodDemand(t *testing.T) {
	pkg := ownershipTestFile(t)
	leaf := pkg("leaf", `type A int
func(A) Value() int
type B int
func(B) Other() int
`)
	bridge := pkg("bridge", `import "leaf"
type Entry struct{ Active leaf.A; Spare leaf.B }
func New() Entry
`, leaf)
	ops := pkg("ops", `func Read(x Reader){ x.Value() }`)
	app := pkg("main", `import("bridge";"ops")
func main(){ ops.Read(bridge.New().Active); _=unrelated.Other() }`, bridge, ops)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, ops: true, leaf: true})
	if got, want := leaf.Internal.OwnershipRoots, "ownershiproots .Value A B\n"; got != want {
		t.Fatalf("leaf roots %q, want %q", got, want)
	}
	if got, want := bridge.Internal.OwnershipRoots, "ownershiproots New\n"; got != want {
		t.Fatalf("bridge roots %q, want %q", got, want)
	}
}

// Compare the work queue with repeated whole-graph scans. A selector
// discovered through one method can unlock a field on an earlier path,
// including through cycles. Only the receiver package declares methods.
func FuzzOwnershipResults(f *testing.F) {
	f.Add([]byte{0, 1, 2, 1, 4, 0, 0, 2, 0, 2, 5, 0, 0, 0, 7, 5, 0, 11})
	f.Add([]byte{0, 1, 0, 1, 2, 0, 2, 1, 0, 2, 7, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		caller, bridge, leaf := new(Package), new(Package), new(Package)
		caller.Internal.Imports = []*Package{bridge}
		keys := []templateFunc{
			{bridge, "Get"}, {leaf, "A"}, {leaf, "B"}, {leaf, "C"},
			{leaf, ".Read"}, {leaf, ".Write"}, {leaf, ".Close"}, {leaf, ".Open"},
		}
		g := make(templateGraph)
		if len(data) > 512 {
			return
		}
		for len(data) >= 3 {
			from, to, gate := keys[data[0]%8], keys[data[1]%8], data[2]
			data = data[3:]
			u := g[from]
			switch {
			case gate%4 == 3:
				u.methods = append(u.methods, keys[4+gate/4%4].name)
			case strings.HasPrefix(to.name, "."):
				u.results = append(u.results, resultEdge{to.name, to})
			case gate%4 == 0:
				u.results = append(u.results, resultEdge{"", to})
			default:
				u.results = append(u.results, resultEdge{keys[4+gate%4].name, to})
			}
			g[from] = u
		}
		uses := map[*Package]map[string]bool{bridge: {}, leaf: {}}
		g.retainMethods(caller, []templateFunc{keys[0], {bridge, ".Read"}}, uses, nil)
		live := map[templateFunc]bool{keys[0]: true}
		selected := map[string]bool{"": true, ".Read": true}
		for {
			before := len(live) + len(selected)
			for fn, u := range g {
				if live[fn] {
					for _, name := range u.methods {
						selected[name] = true
					}
					for _, edge := range u.results {
						if selected[edge.selector] {
							live[edge.target] = true
						}
					}
				}
			}
			if before == len(live)+len(selected) {
				break
			}
		}
		for _, key := range keys[4:] {
			if got := uses[leaf][key.name]; got != live[key] {
				t.Fatalf("%s requested = %t, want %t", key.name, got, live[key])
			}
		}
	})
}
