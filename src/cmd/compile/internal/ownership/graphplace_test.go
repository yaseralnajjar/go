// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

const listMain = `package main
import "container/list"
`

func TestClosedGraph(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"zero", `var q list.List
 println(q.Len(),q.Front()==nil)
 a:=q.PushFront(3)
 println(a.Value.(int),q.Len())`, "0 true\n3 1\n"},
		{"detach", `q:=list.New()
 a:=q.PushBack(3)
 b:=q.PushFront(6)
 next:=b.Next()
 q.Remove(b)
 println(next==a,a.Prev()==nil,b.Next()==nil,b.Value.(int))`, "true true true 6\n"},
		{"reset", `q:=list.New()
 a:=q.PushBack(8)
 b:=q.PushBack(9)
 l:=q.Init()
 println(b.Prev()==a,l==q,q.Len(),a.Next()==b)
 q.PushBack(12)
 println(a.Next()==b,q.Front().Value.(int))`, "true true 0 true\ntrue 12\n"},
		{"foreign", `a:=list.New()
 b:=list.New()
 x:=a.PushBack(18)
 b.PushBack(7)
 println(b.Remove(x).(int),a.Len(),b.Len(),a.Front()==x)`, "18 1 1 true\n"},
		{"text", `q:=list.New()
 x:=q.PushBack("one")
 q.PushFront("two")
 q.MoveToFront(x)
 println(q.Front().Value.(string),q.Back().Value.(string))`, "one two\n"},
		{"walk", `q:=list.New()
 n:=81
 a:=q.PushBack(n)
 n=7
 q.PushFront(n)
 q.InsertAfter(42,a)
 q.MoveToBack(a)
 sum:=0
 for e:=q.Front();e!=nil;e=e.Next(){sum+=e.Value.(int);println(e.Value.(int))}
 for p:=q.Back();p!=nil;p=p.Prev(){println(p.Value.(int))}
 println(sum)`, "7\n42\n81\n81\n42\n7\n130\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", listMain+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Decode Element first. Its methods require the complete underlying
// type of List, which itself embeds an Element.
func TestClosedGraphImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "group/add.go", `package group
import "container/list"
func Add(q *list.List,x int)*list.Element{return q.PushBack(x)}`)
	write(t, dir, "main.go", listMain+`import "example.org/check/group"
func payload(e *list.Element) int { return e.Value.(int) }
func main(){
 q:=list.New()
 a:=group.Add(q,88)
 q.PushBack(7)
 println(payload(a),q.Len())
}`)
	checkProfiles(t, dir, "88 2\n")
}

const embeddedGraph = `package main
type Root struct{ X Item }
type Item struct{ p *Root; next *Item; value int }
func(r *Root) Init(){r.X.p=r;r.X.value=7;r.X.next=&r.X}
func(r *Root) Change()int{r.X.value=0;return 1}
`

func TestClosedGraphCopy(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", embeddedGraph+`
func main(){
 var r Root
 r.Init()
 b:=r
 w:=&b.X
 b.X.value=66
 println(r.X.value,b.X.value,b.X.p==&r,w==&r.X,w.p==&b,w.value,w.next==&r.X)
}`)
	checkProfiles(t, dir, "7 66 true false false 66 true\n")
}

// A literal copies inline state at construction and keeps the original
// targets of its links. Conditional mutations must follow only the arm
// selected by the graph, including short-circuit evaluation.
func TestClosedGraphLiterals(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", embeddedGraph+`
func(r *Root) Value()int{return r.X.value}
func classify(n int) int {
 r:=Root{X: Item{value:n}}
 if r.Value()>0 { return 1 }
 return 0
}
func main(){
 a:=Root{}
 a.Init()
 b:=Root{X:a.X}
 c:=&Root{X:Item{p:&a,next:&b.X,value:6}}
 if b.X.p==&a && b.X.next==&a.X {
    b.X.value=42
    if c.X.next==&a.X { a.X.value=100 } else { c.X.value=5 }
 } else { b.X.value=0 }
 if c.X.p==&a || a.Change()==1 {println(a.X.value,b.X.value,c.X.next.value,c.X.value)}
 println(classify(1),classify(-1))
}
`)
	checkProfiles(t, dir, "7 42 42 5\n1 0\n")
}

// A call can replace a field of the copied object before the implicit
// load, even though no single field read occurs in the source.
func TestClosedGraphLiteralConflict(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", embeddedGraph+`
func consume(r *Root,n int)int{return r.X.value+n}
func main(){
 a:=new(Root)
 a.Init()
 println(consume(&Root{X:a.X}, a.Change()))
}
`)
	rejectProfilesWith(t, dir, "graph field read and replacement")
}

func TestClosedGraphConditionalEscape(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", embeddedGraph+`
func update(n int) int {
 a:=Root{}
 a.Init()
 a.X.value=n
 if a.X.value>0 {a.Change()}
 return a.X.value
}
func main(){println(update(1))}
`)
	rejectProfiles(t, dir)
}

func TestClosedGraphReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"assertion", "println(x.Value.(uint))"},
		{"nil", "println(x.Next().Value.(int))"},
		{"pointer", "l.PushBack(new(int))"},
		{"capture", "f:=func(){println(l.Len())};f()"},
		{"global", "global=x"},
		{"launch", "go l.Remove(x)"},
		{"effect", "l.PushBack(effect())"},
		{"dynamic", "if effect()>0{l.Remove(x)}"},
		{"cycle", "for e:=l.Front();e!=nil;e=l.Front(){println(e.Value.(int))}"},
		{"method", "f:=l.Front;println(f()==x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			if tc.name == "global" {
				write(t, dir, "global.go", listMain+"var global *list.Element")
			}
			write(t, dir, "main.go", listMain+`
func effect()int{println(22);return 3}
func main(){
 l:=list.New()
 x:=l.PushBack(7)
 println(x!=nil)
 `+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// A simple load is not sequenced relative to a later call in Go.
// Check both direct reads and reads through parameter aliases.
func TestClosedGraphReadConflict(t *testing.T) {
	for _, body := range []string{
		"println(r.X.value,r.Change(),r.X.value)",
		"println(pair(r.X.next.value,call(r),r))",
	} {
		dir := setup(t)
		write(t, dir, "main.go", embeddedGraph+`
func call(r *Root)int{return r.Change()}
func pair(x,y int,r *Root)int{return x+y+r.X.value}
func main(){r:=new(Root);r.Init();`+body+"}")
		rejectProfilesWith(t, dir, "graph field read and replacement")
	}
}

// Use a flat sequence as an independent model. Check links in both
// directions after each move, including no-ops and adjacent swaps.
func TestClosedGraphTraces(t *testing.T) {
	rng := rand.New(rand.NewPCG(812, 496))
	var source, want strings.Builder
	source.WriteString(listMain + "func main(){\nq:=list.New()\n")
	order := []int{0, 1, 2, 3, 4}
	for _, x := range order {
		fmt.Fprintf(&source, "e%d:=q.PushBack(%d)\n", x, x)
	}
	for range 32 {
		i, j := rng.IntN(len(order)), rng.IntN(len(order))
		a, b := order[i], order[j]
		after := rng.IntN(2) == 1
		op := "MoveBefore"
		if after {
			op = "MoveAfter"
		}
		fmt.Fprintf(&source, "q.%s(e%d,e%d)\n", op, a, b)
		if a != b {
			order = slices.Delete(order, i, i+1)
			at := slices.Index(order, b)
			if after {
				at++
			}
			order = slices.Insert(order, at, a)
		}
		for k, x := range order {
			prev, next := "nil", "nil"
			if k > 0 {
				prev = fmt.Sprintf("e%d", order[k-1])
			}
			if k+1 < len(order) {
				next = fmt.Sprintf("e%d", order[k+1])
			}
			fmt.Fprintf(&source, "println(e%d.Prev()==%s,e%d.Next()==%s)\n", x, prev, x, next)
			want.WriteString("true true\n")
		}
	}
	source.WriteString("}\n")
	dir := setup(t)
	write(t, dir, "main.go", source.String())
	checkProfiles(t, dir, want.String())
}
