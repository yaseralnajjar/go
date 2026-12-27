// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

// prelude has the types and functions that random functions use. The
// functions have in common that a caller has to know more about them than
// that they return a pointer.
const prelude = `package p

import "unsafe"
import "dep"

type node struct {
	next, other *node
	pair        [2]*node
	str         string
	fun         func(*node) *node
	any         any
	v           int
}

func (p *node) link(q *node) *node { p.next = q; return p.other }
func (p *node) self(q *node) *node { if q != nil { return q }; return p }
func (p *node) expose(q *node) *node { global = p; return q }
func (n node) first(q *node) *node { return n.next }

type linker interface {
	link(*node) *node
	self(*node) *node
	expose(*node) *node
}

type outer struct {
	q *node
	*node
}

type name struct{ s string }

var global *node
var hook func(*node) *node
var coin bool

func invoke(f func()) { f() }
func same(p *node) *node { return p }
func publish(p *node) *node { global = p; return nil }
func forget(p *node) *node { return nil }
func apply(f func(*node) *node, p *node) *node { return f(p) }
func either(p *node) *node { if coin { return p }; return new(node) }
func bind(p, q *node) func(*node) *node { return func(r *node) *node { p.next = r; return q } }
func set(pp **node, q *node) *node { *pp = q; return q }
func grab(pp **node) *node { *pp = global; return nil }
func lookup(m map[string]*node, s string) *node { return m[s] }
func suffix(s, t string) string { return s + t }
func drain(c chan *node) *node { select { case p := <-c: return p; default: }; return nil }
func twins(x *node) (r, s *node) { a, b := new(node), new(node); a.next, b.next = b, a; a.other = x; return a, b }
func applyNode(f func(p, q *node) *node, p, q *node) *node { return f(p, q) }
func applyOuter(f func(o *outer, q *node) *node, o *outer, q *node) *node { return f(o, q) }
func bytesOf(s string) []byte { return []byte(s) }
func textOf(b []byte) string { return string(b) }
func find(m map[name]*node, b []byte) *node { return m[name{string(b)}] }
func keepText(p ***string) { dep.Keep3(p) }
func system(p *string, b []byte) { dep.System(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(unsafe.SliceData(b)))) }

// Conversions, and an array found in an interface.

type pipe struct {
	both chan *node
	in   <-chan *node
	out  chan<- *node
}

func half(s []*node) *[2]*node { return (*[2]*node)(s) }
func arrayOf(x any) *[2]*node { return x.(*[2]*node) }
func lendIn(a, b *pipe, c chan *node) <-chan *node { a.in = c; return b.in }
func lendOut(a, b *pipe, c chan *node) chan<- *node { a.out = c; return b.out }
func poll(c <-chan *node) *node { select { case p := <-c: return p; default: }; return nil }
func offer(c chan<- *node, p *node) { select { case c <- p: default: } }

// Functions that return the address of a part, which leads to the whole.

type server struct {
	log  *node
	conn conn
}

type conn struct {
	server *server
	p      *node
}

type slot struct {
	val **node
	all []slot
	n   int
}

func newConn(p *node) *conn { s := new(server); s.log = p; s.conn.server = s; return &s.conn }
func ownerOf(c *conn) any { return c.server }
func slots(p **node) *slot { s := make([]slot, 2); s[0].val = p; s[0].all = s; s[1].all = s; return &s[1] }
func counted(p **node) (*int, *slot) { s := make([]slot, 2); s[0].val = p; s[0].all = s; s[1].all = s; return &s[1].n, &s[1] }

// Keys that lead to other storage, and a second result for a map of bool.

type couple struct{ a, b *node }

type keeper struct {
	k *node
	m map[*node]bool
}

func peel(p *node) (*node, bool) { return p.next, true }
func taken(pp **node) (*node, bool) { p := *pp; *pp = nil; return p, true }

// A struct with more words than the analysis tells apart.

type wide struct {
	tail                tail
	a, b, c, d, e, f, g ten
}

type tail struct {
	str string
	p   *node
}

type ten struct{ p0, p1, p2, p3, p4, p5, p6, p7, p8, p9 *int }

// The declaration of between only promises that it keeps nothing.
//
//go:noescape
//go:linkname between p.betweenBody
func between(dst, src []*node)
func betweenBody(dst, src []*node) { copy(dst, src) }

// Generic code that only moves values.

type cell[T any] struct {
	val  T
	next *cell[T]
}

type stack[T any] struct{ top *cell[T] }

func (s *stack[T]) push(x T) *stack[T] { s.top = &cell[T]{x, s.top}; return s }
func (s *stack[T]) pop() (x T) { if s.top == nil { return }; x = s.top.val; s.top = s.top.next; return }
func (s *stack[T]) peek() T { return s.top.val }
func (s *stack[T]) trade(x T) T { y := s.top.val; s.top.val = x; return y }
func (s *stack[T]) rotate(x T) T { y := s.pop(); s.push(x); return y }

type list[T any] struct{ items []T }

func (l *list[T]) add(x T) { l.items = append(l.items, x) }
func (l *list[T]) get() T { return l.items[0] }
func (l *list[T]) each(f func(T) T) (r T) { for _, x := range l.items { r = f(x) }; return }

func pass[T any](x T) T { return x }
func choose[T any](x, y T) T { if coin { return x }; return y }
func other[T comparable](x, y T) T { if x == y { return y }; return x }
func swap[T any](x, y *T) { *x, *y = *y, *x }
func exchange[T any](p *T, x T) T { y := *p; *p = x; return y }
func fresh[T any](x T) *T { p := new(T); *p = x; return p }
func lazy[T any](x T) func() T { return func() T { return x } }
func through[T any](f func(T) T, x T) T { return f(x) }
func stacked[T any](x, y T) T { s := new(stack[T]); s.push(x).push(y); s.pop(); return s.peek() }
func collected[T any](x, y T) T { l := new(list[T]); l.add(x); l.add(y); return l.each(func(z T) T { return choose(z, x) }) }

// Generic code that converts a type parameter to an interface or back. What
// it does depends on the type argument, which many share a shape with.

type registry[T any] struct{ m map[string]any }

func (r *registry[T]) put(k string, x T) { r.m[k] = x }
func (r *registry[T]) get(k string) T { x, _ := r.m[k].(T); return x }

func as[T any](x any) T { y, _ := x.(T); return y }
func must[T any](x any) T { return x.(T) }
func behind[T any](x any) *T { y, _ := x.(*T); return y }
func unwrap[T any](x any) (r T) { switch y := x.(type) { case T: r = y; case *T: r = *y }; return }
func into[T any](x T) *node { y, _ := any(x).(*node); return y }
func exact[T comparable](x T) *node { y, _ := any(x).(*node); return y }
func nodeOf[T any](x T) *node {
	switch y := any(x).(type) {
	case *node:
		return y
	case node:
		return y.next
	case **node:
		return *y
	case linker:
		return y.self(nil)
	case func(*node) *node:
		return y(nil)
	}
	return nil
}
func convert[A, B any](x A) B { return any(x).(B) }
func boxed[T any](x T) any { return x }
func linkerOf[T any](x T) linker { l, _ := any(x).(linker); return l }
func fromLinker[T any](l linker) T { x, _ := l.(T); return x }
func toLinker[T linker](x T) linker { return x }
func linked[T linker](x T, q *node) *node { return x.link(q) }
func bound[T linker](x T) func(*node) *node { return x.self }
func inside[T any](p *node) T { var x any = &node{next: p}; y, _ := x.(T); x = nil; return y }
func stored[T any](x T) T { r := &registry[T]{m: make(map[string]any)}; r.put("k", x); return r.get("k") }
`

// A kind is a type of variable.
type kind uint8

const (
	kNode kind = iota
	kStr
	kFun
	kAct
	kAny
	kSlice
	kArr
	kElem
	kMap
	kChan
	kLink
	kStruct
	kBytes
	kName
	kTable
	kOuter
	kRef1
	kRef2
	kRef3
	kStack
	kList
	kRegistry
	kHalf
	kIn
	kOut
	kPipe
	kServer
	kConn
	kSlot
	kParam // the type parameter of a generic function

	// These are less frequent. Statements of their own use them.
	kSet
	kLinks
	kKeyed
	kPairs
	kCouple
	kKeeper
	kWide
	kWideRef
	kTail
	kPair
	kLists
	kTexts
	numKinds
)

var kindTypes = [numKinds]string{
	kNode: "*node", kStr: "string", kFun: "func(*node) *node", kAct: "func()", kAny: "any", kSlice: "[]*node", kArr: "[2]*node",
	kElem: "**node", kMap: "map[string]*node", kChan: "chan *node", kLink: "linker", kStruct: "node",
	kBytes: "[]byte", kName: "name", kTable: "map[name]*node", kOuter: "outer", kRef1: "*string", kRef2: "**string", kRef3: "***string",
	kStack: "*stack[*node]", kList: "*list[*node]", kRegistry: "*registry[*node]", kParam: "T",
	kHalf: "*[2]*node", kIn: "<-chan *node", kOut: "chan<- *node", kPipe: "*pipe", kServer: "*server", kConn: "*conn", kSlot: "*slot",
	kSet: "map[*node]bool", kLinks: "map[*node]*node", kKeyed: "map[any]*node", kPairs: "map[couple]*node", kCouple: "couple", kKeeper: "keeper",
	kWide: "wide", kWideRef: "*wide", kTail: "tail", kPair: "dep.Pair", kLists: "dep.Lists", kTexts: "dep.Texts",
}

// The type arguments for generic functions. Each of *node, **node and
// *string has the shape of any other pointer.
var (
	// for the prelude
	typeArgs = []kind{kNode, kNode, kNode, kNode, kStr, kFun, kAny, kSlice, kStruct, kElem, kMap, kChan, kRef1, kLink, kBytes, kHalf, kIn, kServer}

	// Slices of these grow in the same way.
	wordArgs = []kind{kNode, kNode, kFun, kElem, kMap, kChan, kRef1, kHalf, kIn, kServer}

	// TestCompiled can describe interfaces that hold one of these.
	anyArgs = []kind{kNode, kNode, kStr, kFun, kAny, kSlice, kStruct, kElem, kMap, kLink, kBytes}

	// For random functions. The compiler makes a copy of the function for
	// each shape, so there are only a few.
	randomArgs = []kind{kNode, kNode, kNode, kElem, kElem, kStr, kAny, kStruct}
)

// A generator writes random functions.
type generator struct {
	*rand.Rand
	out     *strings.Builder
	depth   int
	funcs   []signature
	next    int // for naming variables
	vars    [numKinds][]string
	results []kind // of the current function or closure
	named   bool   // the results have names
	loop    bool   // inside a loop of the current function
	inFunc  int    // nesting of closures
	generic bool   // the current function has a type parameter
}

type signature struct {
	param   kind // the third parameter, after two of type *node
	three   bool // it exists
	result  kind // the second result, after one of type *node
	two     bool // it exists
	generic bool // there is a type parameter T, and the last parameter has that type
}

func randomProgram(seed int64, n int) string {
	g := &generator{Rand: rand.New(rand.NewSource(seed)), out: new(strings.Builder)}
	g.out.WriteString(prelude)
	for i := range n {
		sig := signature{
			param:   []kind{kStr, kFun, kAny, kSlice, kElem, kMap, kChan, kBytes}[g.Intn(8)],
			three:   g.Intn(2) == 0,
			result:  []kind{kNode, kNode, kStr, kFun, kAny, kSlice, kMap, kBytes}[g.Intn(8)],
			two:     g.Intn(2) == 0,
			generic: i > 0 && g.Intn(12) == 0,
		}
		if sig.generic && g.Intn(2) == 0 {
			sig.result = kParam
		}
		g.funcs = append(g.funcs, sig)
		g.vars = [numKinds][]string{kNode: {"p", "q", "r"}}
		g.results, g.named, g.generic = []kind{kNode}, true, sig.generic
		name, params, results := fmt.Sprintf("random%d", i), "p, q *node", "r *node"
		if sig.three {
			params += ", t " + kindTypes[sig.param]
			g.vars[sig.param] = append(g.vars[sig.param], "t")
		}
		if sig.generic {
			name = fmt.Sprintf("generic%d[T any]", i)
			params += ", u T"
			g.vars[kParam] = []string{"u"}
		}
		if sig.two {
			results += ", s " + kindTypes[sig.result]
			g.vars[sig.result] = append(g.vars[sig.result], "s")
			g.results = append(g.results, sig.result)
		}
		fmt.Fprintf(g.out, "\nfunc %s(%s) (%s) {\n", name, params, results)
		if i > 0 && g.funcs[i-1].generic && !sig.generic {
			g.callStmt(i - 1) // only calls run a generic function
		}
		g.stmts(3 + g.Intn(6))
		if g.Intn(3) == 0 {
			vals := g.expr(kNode, 2)
			if sig.two {
				vals += ", " + g.expr(sig.result, 1)
			}
			g.line("return %s", vals)
		} else {
			g.line("return")
		}
		g.out.WriteString("}\n")
	}
	return g.out.String() + randomGroups(seed, n/20)
}

func (g *generator) line(format string, args ...any) {
	g.out.WriteString(strings.Repeat("\t", g.depth+1))
	fmt.Fprintf(g.out, format, args...)
	g.out.WriteByte('\n')
}

func (g *generator) pick(list ...string) string { return list[g.Intn(len(list))] }

func (g *generator) pickKind(list []kind) kind { return list[g.Intn(len(list))] }

// anyKind returns a kind of which the current function can have variables.
func (g *generator) anyKind() kind {
	if g.generic && g.Intn(5) == 0 {
		return kParam
	}
	if g.Intn(8) == 0 {
		return kParam + 1 + kind(g.Intn(int(numKinds-kParam-1)))
	}
	return kind(g.Intn(int(kParam)))
}

func (g *generator) name() string {
	g.next++
	return fmt.Sprintf("x%d", g.next)
}

// variable returns a variable of kind k, or "" if there is none.
func (g *generator) variable(k kind) string {
	if len(g.vars[k]) == 0 {
		return ""
	}
	return g.pick(g.vars[k]...)
}

// declare writes a declaration of a new variable. The variable counts as
// used.
func (g *generator) declare(k kind, value string) string {
	x := g.name()
	g.line("var %s %s = %s", x, kindTypes[k], value)
	g.add(k, x)
	g.line("_ = %s", x)
	return x
}

func (g *generator) add(k kind, x string) {
	g.vars[k] = append(g.vars[k][:len(g.vars[k]):len(g.vars[k])], x)
}

// block writes a nested list of statements with a scope of its own.
func (g *generator) block(n int) {
	vars := g.vars
	g.depth++
	g.stmts(n)
	g.depth--
	g.vars = vars
}

func (g *generator) stmts(n int) {
	for range n {
		g.stmt()
	}
}

// function returns the text of a function literal.
func (g *generator) function(k kind) string {
	outer, vars := *g, g.vars
	var body strings.Builder
	g.out = &body
	g.loop, g.named, g.results = false, false, nil
	g.inFunc++
	param, result := "", ""
	if k == kFun {
		x := g.name()
		g.add(kNode, x)
		param, result = x+" *node", " *node"
		g.results = []kind{kNode}
	}
	g.block(1 + g.Intn(3))
	if k == kFun {
		g.depth++
		g.line("return %s", g.expr(kNode, 1))
		g.depth--
	}
	g.out, g.loop, g.named, g.results, g.inFunc, g.vars = outer.out, outer.loop, outer.named, outer.results, outer.inFunc, vars
	return fmt.Sprintf("func(%s)%s {\n%s%s}", param, result, body.String(), strings.Repeat("\t", g.depth+1))
}

// typedNil returns the zero value of a kind whose type is not an array.
func typedNil(k kind) string {
	switch k {
	case kStr:
		return `""`
	case kNode, kAny, kLink:
		return "nil"
	case kParam:
		return "*new(T)"
	case kStruct, kName, kOuter, kCouple, kKeeper, kWide, kTail, kPair, kLists, kTexts:
		return kindTypes[k] + "{}"
	}
	return "(" + kindTypes[k] + ")(nil)"
}

// expr returns an expression of kind k.
func (g *generator) expr(k kind, depth int) string {
	node := func() string { return g.expr(kNode, depth-1) }
	for {
		if x := g.variable(k); x != "" && g.Intn(3) == 0 {
			return x
		}
		if depth < 0 {
			if k == kArr {
				return "p.pair"
			}
			return typedNil(k)
		}
		if g.Intn(12) == 0 {
			if x := g.genericExpr(k, depth); x != "" {
				return x
			}
		}
		x := ""
		switch k {
		case kNode:
			x = g.nodeExpr(depth)
		case kStr:
			str := func() string { return g.expr(kStr, depth-1) }
			switch g.Intn(14) {
			case 0:
				x = g.pick(`""`, `"k"`, `"xy"`)
			case 1, 2:
				x = g.variable(kNode) + ".str"
			case 3, 4:
				x = str() + " + " + str()
			case 5:
				x = "string([]byte(" + str() + "))"
			case 6:
				x = "suffix(" + str() + ", " + str() + ")"
			case 7:
				x = "min(" + str() + ", " + str() + ")"
			case 8:
				x = g.pick("string(", "textOf(") + g.expr(kBytes, depth-1) + ")"
			case 9:
				if y := g.variable(kName); y != "" {
					x = y + ".s"
				}
			case 10:
				if i := g.Intn(4); i == 0 {
					x = "dep.Get0(" + str() + ")"
				} else if y := g.variable(kRef1 + kind(i-1)); y != "" {
					x = fmt.Sprintf("dep.Get%d(%s)", i, y)
				}
			case 11:
				if i := g.Intn(3); g.variable(kRef1+kind(i)) != "" {
					x = strings.Repeat("*", i+1) + g.variable(kRef1+kind(i))
				}
			case 12:
				if y := g.variable(g.pickKind([]kind{kWide, kWideRef})); y != "" {
					x = y + ".tail.str"
				} else if y := g.variable(kTail); y != "" {
					x = y + ".str"
				}
			case 13:
				if y := g.variable(kTexts); y != "" {
					x = y + g.pick(".S", ".T")
				} else if y := g.variable(kPair); y != "" {
					x = "*" + y + g.pick(".A", ".B")
				}
			}
			if strings.Count(x, `"`) > 2 {
				x = "" // it may be a constant
			}
		case kFun:
			switch g.Intn(11) {
			case 0:
				x = g.pick("same", "publish", "forget", "either", "hook")
			case 1, 2, 3:
				x = g.variable(kNode) + g.pick(".link", ".self", ".expose", ".first")
			case 4:
				x = fmt.Sprintf("bind(%s, %s)", node(), node())
			case 5:
				x = g.variable(kNode) + ".fun"
			case 6:
				if y := g.variable(kLink); y != "" {
					x = y + g.pick(".link", ".self", ".expose")
				}
			case 7:
				x = g.pick("pass[*node]", "into[*node]", "exact[*node]", "nodeOf[*node]", "stored[*node]", "bound[*node]("+node()+")")
			case 8:
				if y := g.variable(kStack); y != "" {
					x = y + g.pick(".trade", ".rotate")
				}
			default:
				if g.inFunc < 2 && g.depth < 4 {
					x = g.function(kFun)
				}
			}
		case kAct:
			if g.inFunc < 2 {
				x = g.function(kAct)
			} else {
				x = typedNil(k)
			}
		case kAny:
			switch g.Intn(10) {
			case 0:
				x = "nil"
			case 1, 2:
				x = "any(" + node() + ")"
			case 3:
				x = "any(" + g.expr(kStr, 0) + ")"
			case 4:
				x = "any(" + g.expr(kFun, depth-1) + ")"
			case 5:
				x = "any(" + g.expr(kStruct, depth-1) + ")"
			case 6:
				x = "any(" + g.expr(kSlice, depth-1) + ")"
			case 7:
				x = g.variable(kNode) + ".any"
			case 8:
				k := g.pickKind(anyArgs)
				x = fmt.Sprintf(g.pick("boxed[%s](%s)", "convert[%s, any](%s)"), kindTypes[k], g.expr(k, depth-1))
			case 9:
				if g.generic {
					x = g.pick("any(", "boxed[T](") + g.expr(kParam, depth-1) + ")"
				}
			}
		case kSlice:
			slice := func() string { return g.expr(kSlice, depth-1) }
			switch g.Intn(10) {
			case 9:
				if y := g.variable(kHalf); y != "" {
					x = y + g.pick("[:]", "[:1]")
				}
			case 0:
				x = "make([]*node, 1)"
			case 1:
				x = "make([]*node, 1, 2)"
			case 2:
				x = "[]*node{" + node() + ", " + node() + "}"
			case 3, 4:
				x = "append(" + slice() + ", " + node() + ")"
			case 5:
				x = "append(" + slice() + ", " + slice() + "...)"
			case 6:
				if y := g.variable(kSlice); y != "" {
					x = y + g.pick("[:1]", "[1:]", "[:0]", "[:2]")
				}
			case 7:
				if y := g.variable(kArr); y != "" {
					x = y + g.pick("[:]", "[1:]")
				}
			case 8:
				x = g.variable(kNode) + ".pair[:]"
			}
		case kArr:
			switch g.Intn(3) {
			case 2:
				if y := g.variable(kHalf); y != "" {
					x = "*" + y
				}
			case 0:
				x = "[2]*node{" + node() + ", " + node() + "}"
			case 1:
				x = g.variable(kNode) + ".pair"
			}
		case kElem:
			switch g.Intn(7) {
			case 6:
				if y := g.variable(g.pickKind([]kind{kWide, kWideRef})); y != "" {
					x = "&" + y + ".tail.p"
				}
			case 5:
				if y := g.variable(kHalf); y != "" {
					x = "&" + y + g.pick("[0]", "[1]")
				} else if y := g.variable(kConn); y != "" {
					x = "&" + y + ".p"
				}
			case 0:
				x = "&" + g.variable(kNode) + g.pick(".next", ".pair[0]", ".pair[1]")
			case 1, 2:
				if y := g.variable(kArr); y != "" {
					x = "&" + y + g.pick("[0]", "[1]")
				}
			case 3:
				if y := g.pick(g.vars[kNode]...); strings.HasPrefix(y, "x") {
					x = "&" + y
				}
			case 4:
				x = "fresh[*node](" + node() + ")"
			}
		case kMap:
			switch g.Intn(2) {
			case 0:
				x = "make(map[string]*node)"
			case 1:
				x = "map[string]*node{" + g.expr(kStr, 0) + ": " + node() + "}"
			}
		case kChan:
			x = "make(chan *node, 2)"
		case kLink:
			switch g.Intn(4) {
			case 0:
				x = "toLinker[*node](" + node() + ")"
			case 1:
				k := g.pickKind(typeArgs)
				x = fmt.Sprintf("linkerOf[%s](%s)", kindTypes[k], g.expr(k, depth-1))
			default:
				x = "linker(" + g.pick(g.vars[kNode]...) + ")"
			}
		case kStruct:
			switch g.Intn(3) {
			case 0:
				x = "*" + g.variable(kNode)
			case 1:
				x = fmt.Sprintf("node{next: %s, str: %s}", node(), g.expr(kStr, 0))
			case 2:
				x = fmt.Sprintf("node{pair: %s, any: %s}", g.expr(kArr, depth-1), g.expr(kAny, depth-1))
			}
		case kBytes:
			x = g.pick("[]byte(", "[]byte(", "bytesOf(") + g.expr(kStr, depth-1) + ")"
		case kName:
			x = "name{" + g.expr(kStr, depth-1) + "}"
		case kTable:
			x = g.pick("make(map[name]*node)", "map[name]*node{"+g.expr(kName, 0)+": "+node()+"}")
		case kOuter:
			x = fmt.Sprintf("outer{%s, %s}", node(), node())
		case kRef1:
			switch y := g.variable(kStr); {
			case g.variable(kPair) != "" && g.Intn(4) == 0:
				x = g.variable(kPair) + g.pick(".A", ".B")
			case g.Intn(4) == 0:
				i := g.Intn(2)
				x = fmt.Sprintf("dep.New%d(%s)", i, g.expr([]kind{kStr, kRef1}[i], depth-1))
			case g.Intn(4) == 0:
				x = "&" + g.variable(kNode) + ".str"
			case y != "":
				x = "&" + y
			default:
				x = "new(string)"
			}
		case kRef2, kRef3:
			if y := g.variable(k - 1); y != "" {
				x = "&" + y
			} else {
				x = typedNil(k)
			}
		case kStack:
			switch y := g.variable(kStack); {
			case y != "" && g.Intn(2) == 0:
				x = y + ".push(" + node() + ")"
			case g.Intn(2) == 0:
				x = "&stack[*node]{top: &cell[*node]{val: " + node() + "}}"
			default:
				x = "new(stack[*node])"
			}
		case kList:
			x = g.pick("new(list[*node])", "&list[*node]{items: "+g.expr(kSlice, depth-1)+"}")
		case kRegistry:
			x = "&registry[*node]{m: " + g.pick("make(map[string]any)", `map[string]any{"k": `+g.expr(kAny, depth-1)+"}") + "}"
		case kHalf:
			switch g.Intn(6) {
			case 0:
				x = "new([2]*node)"
			case 1:
				x = "&" + g.variable(kNode) + ".pair"
			case 2:
				if y := g.variable(kArr); y != "" {
					x = "&" + y
				}
			default:
				x = g.halfOf(g.expr(kSlice, depth-1))
			}
		case kIn, kOut:
			c, y := g.expr(kChan, depth-1), g.variable(kPipe)
			switch {
			case y == "" || g.Intn(3) == 0:
				x = "(" + kindTypes[k] + ")(" + c + ")"
			case g.Intn(2) == 0:
				x = y + map[kind]string{kIn: ".in", kOut: ".out"}[k]
			default:
				x = g.lend(k, y, g.variable(kPipe), c)
			}
		case kPipe:
			c := g.expr(kChan, depth-1)
			x = g.pick("new(pipe)", "&pipe{both: "+c+"}", "&pipe{in: "+c+"}", "&pipe{out: "+c+"}")
		case kServer:
			if y := g.variable(kConn); y != "" && g.Intn(4) != 0 {
				x = g.ownerOf(y)
			} else {
				x = "&server{log: " + node() + "}"
			}
		case kConn:
			if y := g.variable(kServer); y != "" && g.Intn(2) == 0 {
				x = "&" + y + ".conn"
			} else {
				x = "newConn(" + node() + ")"
			}
		case kSlot:
			if y := g.variable(kSlot); y != "" && g.Intn(2) == 0 {
				x = "&" + y + g.pick(".all[0]", ".all[1]")
			} else {
				x = "slots(" + g.expr(kElem, depth-1) + ")"
			}
		case kSet:
			if y := g.variable(kKeeper); y != "" && g.Intn(2) == 0 {
				x = y + ".m"
			} else {
				x = g.pick("make(map[*node]bool)", g.entry(k, depth-1))
			}
		case kLinks, kKeyed, kPairs:
			x = g.pick("make("+kindTypes[k]+")", g.entry(k, depth-1))
		case kCouple:
			x = fmt.Sprintf("couple{%s, %s}", node(), node())
		case kKeeper:
			x = fmt.Sprintf("keeper{%s, %s}", node(), g.expr(kSet, depth-1))
		case kWide:
			if y := g.variable(kWideRef); y != "" && g.Intn(2) == 0 {
				x = "*" + y
			} else {
				x = g.pick("wide{}", "wide{tail: "+g.expr(kTail, depth-1)+"}")
			}
		case kWideRef:
			if y := g.variable(kWide); y != "" && g.Intn(2) == 0 {
				x = "&" + y
			} else {
				x = g.pick("new(wide)", "&wide{tail: "+g.expr(kTail, depth-1)+"}")
			}
		case kTail:
			if y := g.variable(g.pickKind([]kind{kWide, kWideRef})); y != "" && g.Intn(2) == 0 {
				x = y + ".tail"
			} else {
				x = fmt.Sprintf("tail{%s, %s}", g.expr(kStr, depth-1), node())
			}
		case kPair:
			x = fmt.Sprintf("dep.Pair{%s, %s}", g.expr(kRef1, depth-1), g.expr(kRef1, depth-1))
		case kLists:
			x = fmt.Sprintf("dep.Lists{make([]*string, 1), []*string{%s, %s}}", g.expr(kRef1, depth-1), g.expr(kRef1, depth-1))
		case kTexts:
			x = fmt.Sprintf("dep.Texts{%s, %s}", g.expr(kStr, depth-1), g.expr(kStr, depth-1))
		case kParam:
			if x = g.genericExpr(k, depth); x == "" || g.Intn(4) == 0 {
				x = typedNil(k)
			}
		}
		if x != "" {
			return x
		}
	}
}

// entry returns a literal of kind k, which is a map, with one entry.
func (g *generator) entry(k kind, depth int) string {
	node := func() string { return g.expr(kNode, depth) }
	key, elem := node(), node()
	switch k {
	case kSet:
		elem = "true"
	case kMap:
		key = `"k"`
	case kKeyed:
		key = g.pick(key, g.expr(kAny, 0))
	case kPairs:
		key = g.expr(kCouple, 0)
	case kTable:
		key = g.expr(kName, 0)
	}
	return fmt.Sprintf("%s{%s: %s}", kindTypes[k], key, elem)
}

// genericExpr returns an expression of kind k that uses generic code, or "".
func (g *generator) genericExpr(k kind, depth int) string {
	if k != kParam && !slices.Contains(typeArgs, k) {
		return ""
	}
	t := kindTypes[k]
	value := func() string { return g.expr(k, depth-1) }
	// boxed returns an interface that often holds a value of kind k.
	boxed := func() string {
		if g.Intn(3) != 0 {
			return "any(" + value() + ")"
		}
		return g.expr(kAny, depth-1)
	}
	switch g.Intn(14) {
	case 0:
		return fmt.Sprintf("pass[%s](%s)", t, value())
	case 1, 2:
		return fmt.Sprintf(g.pick("choose[%s](%s, %s)", "stacked[%s](%s, %s)"), t, value(), value())
	case 3:
		return fmt.Sprintf("lazy[%s](%s)()", t, value())
	case 4:
		return fmt.Sprintf("*fresh[%s](%s)", t, value())
	case 5:
		if slices.Contains(wordArgs, k) {
			return fmt.Sprintf("collected[%s](%s, %s)", t, value(), value())
		}
	case 6:
		return fmt.Sprintf("through[%s](pass[%s], %s)", t, t, value())
	case 7, 8:
		return fmt.Sprintf("as[%s](%s)", t, boxed())
	case 9:
		return fmt.Sprintf("must[%s](%s)", t, boxed())
	case 10:
		return fmt.Sprintf("unwrap[%s](%s)", t, boxed())
	case 11:
		return fmt.Sprintf("stored[%s](%s)", t, value())
	case 12:
		if k == kParam || slices.Contains(anyArgs, k) {
			return fmt.Sprintf("convert[any, %s](%s)", t, boxed())
		}
		return fmt.Sprintf("convert[%s, %s](%s)", t, t, value())
	case 13:
		if x := g.variable(kLink); x != "" {
			return fmt.Sprintf("fromLinker[%s](%s)", t, x)
		}
	}
	return ""
}

// carried returns an expression in which generic code returns the node x, or
// what x leads to.
func (g *generator) carried(x string) string {
	return fmt.Sprintf(g.pick(
		"pass[*node](%s)", "lazy[*node](%s)()", "*fresh[*node](%s)", "stacked[*node](%s, nil)", "collected[*node](nil, %s)", "other[*node](%s, nil)",
		"into[*node](%s)", "into[*node](%s)", "exact[*node](%s)", "nodeOf[*node](%s)", "nodeOf[linker](%s)", "as[*node](%s)", "as[*node](%s)", "must[*node](%s)",
		"unwrap[*node](%s)", "behind[node](%s)", "convert[*node, *node](%s)", "stored[*node](%s)", "fromLinker[*node](%s)",
		"toLinker[*node](%s).self(nil)", "linkerOf[*node](%s).self(nil)", "bound[*node](%s)(nil)", "linked[*node](%s, nil)", "inside[*node](%s)", "inside[*node](%s).next",
	), x)
}

// halfOf returns an expression for the first two elements of slice x.
func (g *generator) halfOf(x string) string {
	return fmt.Sprintf(g.pick("(*[2]*node)(%s)", "half(%s)", "any((*[2]*node)(%s)).(*[2]*node)", "arrayOf((*[2]*node)(%s))", "as[*[2]*node](half(%s))"), x)
}

// lend returns an expression that stores the channel c in pipe x, and has what
// y, which may be the same, holds as a channel of kind k.
func (g *generator) lend(k kind, x, y, c string) string {
	return fmt.Sprintf("%s(%s, %s, %s)", map[kind]string{kIn: "lendIn", kOut: "lendOut"}[k], x, y, c)
}

// ownerOf returns an expression for the server that the conn x leads to.
func (g *generator) ownerOf(x string) string {
	return fmt.Sprintf(g.pick("%s.server", "ownerOf(%s).(*server)", "ownerOf(%s).(*server)", "as[*server](ownerOf(%s))"), x)
}

func (g *generator) nodeExpr(depth int) string {
	node := func() string { return g.expr(kNode, depth-1) }
	switch g.Intn(43) {
	case 40:
		return g.element()
	case 41:
		if x := g.variable(g.pickKind([]kind{kWide, kWideRef})); x != "" {
			return x + ".tail.p"
		}
	case 42:
		return g.part()
	case 36:
		if x := g.variable(kHalf); x != "" {
			return x + g.pick("[0]", "[1]")
		}
	case 37:
		if x := g.variable(kIn); x != "" {
			return "poll(" + x + ")"
		}
	case 38:
		if x := g.variable(kConn); x != "" {
			return x + g.pick(".p", ".server.log")
		}
		if x := g.variable(kServer); x != "" {
			return x + g.pick(".log", ".conn.p")
		}
	case 39:
		if x := g.variable(kSlot); x != "" {
			return "*" + x + g.pick(".val", ".all[0].val")
		}
	case 0:
		return "nil"
	case 1, 2, 3, 4:
		return "new(node)"
	case 5, 6:
		return fmt.Sprintf("&node{next: %s, other: %s}", node(), node())
	case 7, 8:
		return g.variable(kNode) + g.field()
	case 9:
		if x := g.variable(kStruct); x != "" {
			return "&" + x
		}
	case 10:
		if x := g.variable(kSlice); x != "" {
			return x + g.pick("[0]", "[1]")
		}
	case 11:
		if x := g.variable(kArr); x != "" {
			return x + g.pick("[0]", "[1]")
		}
	case 12:
		if x := g.variable(kElem); x != "" {
			return "*" + x
		}
	case 13:
		if x := g.variable(kMap); x != "" {
			return x + "[" + g.expr(kStr, 0) + "]"
		}
	case 14:
		if g.Intn(3) == 0 {
			return "global"
		}
	case 15:
		if x := g.variable(kFun); x != "" {
			return x + "(" + node() + ")"
		}
	case 16:
		return g.variable(kNode) + g.pick(".link(", ".self(", ".first(") + node() + ")"
	case 17:
		return g.pick("same(", "either(", "forget(") + node() + ")"
	case 18:
		return "apply(" + g.expr(kFun, depth-1) + ", " + node() + ")"
	case 19:
		// The call may change a variable that the same statement uses.
		if x := g.expr(kElem, 0); x != typedNil(kElem) {
			return g.pick("set("+x+", "+node()+")", "grab("+x+")", "exchange[*node]("+x+", "+node()+")")
		}
	case 20:
		if x := g.variable(kAny); x != "" {
			return x + ".(*node)"
		}
	case 21:
		if x := g.variable(kChan); x != "" {
			return g.pick("<-"+x, "drain("+x+")")
		}
	case 22:
		if x := g.variable(kLink); x != "" {
			return x + g.pick(".link(", ".self(") + node() + ")"
		}
	case 23:
		if x := g.variable(kMap); x != "" {
			return "lookup(" + x + ", " + g.expr(kStr, 0) + ")"
		}
	case 24, 25:
		if n := g.function1(false); n >= 0 {
			call, _ := g.call(n, depth-1)
			return call
		}
	case 26:
		if x := g.variable(kTable); x != "" {
			return g.pick(x+"["+g.expr(kName, 0)+"]", "find("+x+", "+g.expr(kBytes, 0)+")")
		}
	case 27:
		x := g.pick("(*node).link", "(*node).self", "(*node).first")
		return g.pick(x+"(", "applyNode("+x+", ") + node() + ", " + node() + ")"
	case 28, 29:
		if x := g.variable(kOuter); x != "" {
			f := g.pick("(*outer).link", "(*outer).self", "(*outer).first")
			return g.pick(x+".node", x+".q", "outer.self("+x+", "+node()+")", x+".self("+node()+")", f+"(&"+x+", "+node()+")", "applyOuter("+f+", &"+x+", "+node()+")")
		}
		if x := g.variable(kLink); x != "" {
			return g.pick("linker.link(", "linker.self(") + x + ", " + node() + ")"
		}
	case 30:
		return g.carried(node())
	case 31:
		// These find a node for some type arguments only.
		k := g.pickKind(typeArgs)
		return fmt.Sprintf("%s[%s](%s)", g.pick("into", "nodeOf", "nodeOf"), kindTypes[k], g.expr(k, depth-1))
	case 32:
		k := g.pickKind([]kind{kNode, kAny, kLink})
		return fmt.Sprintf("convert[%s, *node](%s)", kindTypes[k], g.expr(k, depth-1))
	case 33:
		if x := g.variable(kStack); x != "" {
			return x + g.pick(".pop()", ".peek()", ".trade("+node()+")", ".rotate("+node()+")", ".top.val")
		}
	case 34:
		if x := g.variable(kList); x != "" {
			return x + g.pick(".get()", ".items[0]", ".each("+g.expr(kFun, depth-1)+")")
		}
		if x := g.variable(kRegistry); x != "" {
			return x + g.pick(`.get("k")`, `.m["k"].(*node)`)
		}
	case 35:
		if g.generic {
			return fmt.Sprintf(g.pick("any(%s).(*node)", "into[T](%s)", "nodeOf[T](%s)", "convert[T, *node](%s)"), g.expr(kParam, depth-1))
		}
	}
	return ""
}

// element returns an element of a map whose keys are pointers, interfaces or
// structs with pointers, or "".
func (g *generator) element() string {
	if x := g.variable(kLinks); x != "" {
		return x + "[" + g.expr(kNode, 0) + "]"
	}
	if x := g.variable(kKeyed); x != "" {
		return x + "[" + g.pick(g.expr(kNode, 0), g.expr(kStr, 0), g.expr(kAny, 0)) + "]"
	}
	if x := g.variable(kPairs); x != "" {
		return x + "[" + g.expr(kCouple, 0) + "]"
	}
	return ""
}

// part returns a field of a small struct, or "".
func (g *generator) part() string {
	if x := g.variable(kCouple); x != "" {
		return x + g.pick(".a", ".b")
	}
	if x := g.variable(kKeeper); x != "" {
		return x + ".k"
	}
	if x := g.variable(kTail); x != "" {
		return x + ".p"
	}
	return ""
}

// function1 returns the number of a function with one result, or two. It
// is an earlier function, or this one.
func (g *generator) function1(two bool) int {
	for range 5 {
		if n := g.Intn(len(g.funcs)); g.funcs[n].two == two {
			return n
		}
	}
	return -1
}

// call returns a call of function n and the kind of its second result.
func (g *generator) call(n, depth int) (string, kind) {
	sig := g.funcs[n]
	name, result := fmt.Sprintf("random%d", n), sig.result
	args := g.expr(kNode, depth) + ", " + g.expr(kNode, depth)
	if sig.three {
		args += ", " + g.expr(sig.param, depth)
	}
	if sig.generic {
		k := g.pickKind(randomArgs)
		if g.generic && g.Intn(2) == 0 {
			k = kParam
		}
		name = fmt.Sprintf("generic%d[%s]", n, kindTypes[k])
		args += ", " + g.expr(k, depth)
		if result == kParam {
			result = k
		}
	}
	return name + "(" + args + ")", result
}

// callStmt writes a call of function n.
func (g *generator) callStmt(n int) {
	call, result := g.call(n, 1)
	switch {
	case !g.funcs[n].two:
		g.line("%s = %s", g.place(), call)
	case g.Intn(2) == 0:
		x, y := g.name(), g.name()
		g.line("%s, %s := %s", x, y, call)
		g.line("_, _ = %s, %s", x, y)
		g.add(kNode, x)
		g.add(result, y)
	default:
		g.line("%s, _ = %s", g.place(), call)
	}
}

func (g *generator) field() string { return g.pick(".next", ".other", ".next", ".pair[0]", ".pair[1]") }

func (g *generator) cond(depth int) string {
	switch n := g.Intn(10); {
	case n == 0 && depth > 0:
		return fmt.Sprintf("(%s && %s)", g.cond(depth-1), g.cond(depth-1))
	case n == 1 && depth > 0:
		return fmt.Sprintf("(%s || %s)", g.cond(depth-1), g.cond(depth-1))
	case n == 2 && depth > 0:
		return "!(" + g.cond(depth-1) + ")"
	case n == 3:
		return g.variable(kNode) + " != nil"
	case n == 4:
		return fmt.Sprintf("%s == %s", g.variable(kNode), g.variable(kNode))
	case n == 5:
		if x := g.variable(kBytes); x != "" && g.Intn(2) == 0 {
			return "string(" + x + ") == " + g.expr(kStr, 0)
		}
		return g.variable(kNode) + ".str == " + g.expr(kStr, 0)
	case n == 6 && len(g.vars[kNode]) != 0:
		x := g.variable(kNode)
		return fmt.Sprintf("%s == same(%s)", x, g.variable(kNode))
	}
	return "coin"
}

// place returns an assignable expression of type *node.
//
// It is not a field of a wide struct. The machine takes the type of such a
// field from the statement, which must have only one variable.
func (g *generator) place() string {
	for {
		x := ""
		switch g.Intn(16) {
		case 14:
			x = g.element()
		case 15:
			x = g.part()
		case 0, 1:
			x = g.variable(kNode)
		case 12:
			if x = g.variable(kHalf); x != "" {
				x += g.pick("[0]", "[1]")
			}
		case 13:
			if x = g.variable(kConn); x != "" {
				x += g.pick(".p", ".server.log")
			}
		case 9:
			if x = g.variable(kTable); x != "" {
				x += "[" + g.expr(kName, 0) + "]"
			}
		case 10:
			if x = g.variable(kOuter); x != "" {
				x += g.pick(".node", ".q")
			}
		case 11:
			if x = g.variable(kStack); x != "" {
				x += ".top.val"
			}
		case 2, 3:
			x = g.variable(kNode) + g.field()
		case 4:
			if x = g.variable(kArr); x != "" {
				x += g.pick("[0]", "[1]")
			}
		case 5:
			if x = g.variable(kSlice); x != "" {
				x += g.pick("[0]", "[1]")
			}
		case 6:
			if x = g.variable(kElem); x != "" {
				x = "*" + x
			}
		case 7:
			if x = g.variable(kMap); x != "" {
				x += "[" + g.expr(kStr, 0) + "]"
			}
		case 8:
			if g.Intn(4) == 0 {
				x = "global"
			}
		}
		if x != "" {
			return x
		}
	}
}

// placeOf returns an assignable expression of kind k: a node, string or
// interface.
func (g *generator) placeOf(k kind) string {
	if k == kNode {
		return g.place()
	}
	if x := g.variable(k); x != "" && g.Intn(2) == 0 {
		return x
	}
	return g.variable(kNode) + map[kind]string{kStr: ".str", kAny: ".any"}[k]
}

func (g *generator) stmt() {
	nested := g.depth < 3
	switch g.Intn(75) {
	case 0, 1, 2:
		x := g.declare(kNode, g.expr(kNode, 2))
		if g.Intn(4) == 0 && g.named {
			// The result borrows from x until the end of the block.
			g.line("r = %s", x)
			g.line("%s.v = 1", x)
		}
	case 3, 4, 5, 6:
		k := g.anyKind()
		g.declare(k, g.expr(k, 2))
	case 7, 8, 9:
		g.line("%s = %s", g.place(), g.expr(kNode, 2))
	case 10, 11:
		k := g.anyKind()
		if x := g.variable(k); x != "" {
			g.line("%s = %s", x, g.expr(k, 2))
		}
	case 12:
		x := g.variable(kNode)
		if g.Intn(3) != 0 {
			// The old value of x is still in use when x is overwritten.
			y := g.declare(kNode, x)
			g.line("%s.v = 1", x)
			g.line("%s = %s", x, g.expr(kNode, 1))
			x = y
		}
		g.line(g.pick("%s.v = 1", "_ = %s.v"), x)
	case 13:
		x := g.variable(kNode)
		switch g.Intn(3) {
		case 0:
			g.line("%s.str = %s", x, g.expr(kStr, 1))
		case 1:
			g.line("%s.fun = %s", x, g.expr(kFun, 1))
		case 2:
			g.line("%s.any = %s", x, g.expr(kAny, 1))
		}
	case 14:
		if x := g.variable(kStr); x != "" {
			g.line("%s += %s", x, g.expr(kStr, 1))
		}
	case 15:
		if x := g.variable(kStruct); x != "" {
			switch g.Intn(2) {
			case 0:
				g.line("%s%s = %s", x, g.field(), g.expr(kNode, 1))
			case 1:
				g.line("*%s = %s", g.variable(kNode), x)
			}
		}
	case 16, 17:
		g.line("%s, %s = %s, %s", g.place(), g.place(), g.expr(kNode, 1), g.expr(kNode, 1))
	case 18, 19:
		if nested {
			g.line("if %s {", g.cond(2))
			g.block(1 + g.Intn(3))
			if g.Intn(2) == 0 {
				g.line("} else {")
				g.block(1 + g.Intn(3))
			}
			g.line("}")
		}
	case 20, 21:
		if nested {
			g.loopStmt()
		}
	case 22:
		if nested {
			g.line("switch {")
			for i := range 2 {
				g.line("case %s:", g.cond(1))
				g.block(1 + g.Intn(2))
				if i == 0 && g.Intn(3) == 0 {
					g.line("\tfallthrough")
				}
			}
			if g.Intn(2) == 0 {
				g.line("default:")
				g.block(1)
			}
			g.line("}")
		}
	case 23:
		if x := g.variable(kAny); x != "" && nested {
			g.typeSwitch(x)
		}
	case 24, 25:
		if nested {
			g.rangeStmt()
		}
	case 26:
		if g.loop {
			g.line("if coin {")
			g.line("\t%s", g.pick("break", "continue"))
			g.line("}")
		}
	case 27:
		if g.Intn(4) == 0 {
			// The result may be x, and is used after the scope of x.
			x, y := g.name(), g.variable(kNode)
			g.line("{")
			g.line("\t%s := new(node)", x)
			g.line("\t%s = same(%s)", y, x)
			g.line("}")
			g.line("%s.v = 1", y)
		}
	case 28, 29:
		if n := g.function1(true); n >= 0 {
			g.callStmt(n)
		}
	case 30:
		if g.Intn(2) == 0 {
			g.line("%s, %s = twins(%s)", g.place(), g.place(), g.expr(kNode, 1))
		} else {
			g.line("_ = (*node)(%s)", g.expr(kNode, 2))
		}
	case 31, 32:
		if nested && g.inFunc < 2 {
			f := g.declare(kAct, g.expr(kAct, 0))
			g.line(g.pick("%s()", "invoke(%s)"), f)
		}
	case 33:
		if x := g.variable(kFun); x != "" {
			g.line("%s = %s(%s)", g.place(), x, g.expr(kNode, 1))
		}
	case 34:
		if g.Intn(4) == 0 {
			// The call uses x after its scope has ended.
			x := g.name()
			g.line("{")
			g.line("\t%s := new(node)", x)
			g.line("\tdefer func() { %s.v = 1 }()", x)
			g.line("}")
		} else if nested && g.inFunc < 2 {
			g.goDefer()
		}
	case 35:
		if g.Intn(2) == 0 {
			g.line("defer %s%s(%s)", g.variable(kNode), g.pick(".link", ".expose"), g.expr(kNode, 1))
		} else if x := g.variable(kFun); x != "" {
			g.line("defer %s(%s)", x, g.expr(kNode, 1))
		}
	case 36, 37:
		switch {
		case g.Intn(3) == 0:
			g.line("if coin {")
			g.line("\tpanic(%s)", g.expr(kAny, 0))
			g.line("}")
		default:
			var list []string
			for _, k := range g.results {
				list = append(list, g.expr(k, 2))
			}
			g.line("if coin {")
			g.line("\treturn %s", strings.Join(list, ", "))
			g.line("}")
		}
	case 38:
		if x := g.variable(kSlice); x != "" {
			switch g.Intn(4) {
			case 0:
				g.line("clear(%s)", x)
			default:
				g.line("copy(%s, %s)", x, g.expr(kSlice, 1))
			}
		}
	case 39:
		if x := g.variable(kMap); x != "" {
			switch g.Intn(4) {
			case 0:
				g.line("clear(%s)", x)
			case 1:
				g.line("delete(%s, %s)", x, g.expr(kStr, 0))
			default:
				y, ok := g.name(), g.name()
				g.line("%s, %s := %s[%s]", y, ok, x, g.expr(kStr, 0))
				g.line("_, _ = %s, %s", y, ok)
				g.add(kNode, y)
			}
		}
	case 40:
		if x := g.variable(kAny); x != "" {
			k := []kind{kNode, kNode, kStr, kFun, kSlice, kStruct, kLink, kLink, kElem}[g.Intn(9)]
			if g.generic && g.Intn(2) == 0 {
				k = kParam
			}
			y, ok := g.name(), g.name()
			g.line("%s, %s := %s.(%s)", y, ok, x, kindTypes[k])
			g.line("_, _ = %s, %s", y, ok)
			g.add(k, y)
		}
	case 41, 42:
		if x := g.variable(kChan); x != "" {
			switch g.Intn(6) {
			case 0:
				g.line("close(%s)", x)
			case 1, 2, 3:
				g.line("%s <- %s", x, g.expr(kNode, 1))
			default:
				if nested {
					g.selectStmt()
				}
			}
		}
	case 43:
		if g.Intn(3) == 0 {
			g.line("hook = %s", g.expr(kFun, 1))
		}
	case 44, 45:
		if x := g.variable(kBytes); x != "" {
			switch g.Intn(9) {
			case 7, 8:
				// The address is a number for a while. The storage has to
				// exist until there is a pointer to it again.
				y := g.variable(kRef1)
				if y == "" || g.Intn(4) != 0 {
					y = g.declare(kRef1, "new(string)")
					g.line("*%s = %s", y, g.expr(kStr, 0))
				}
				num := g.name()
				g.line("%s := uintptr(unsafe.Pointer(%s))", num, y)
				if g.Intn(4) != 0 {
					g.line("%s = %s", y, g.expr(kRef1, 0))
				}
				z := g.declare(kRef1, "(*string)(unsafe.Pointer("+num+" ^ 0))")
				if n := g.variable(kNode); n != "" {
					g.line("%s.str = *%s", n, z)
				}
			case 0:
				// This writes to x, but changes nothing.
				g.line("copy(%s, %s)", x, x)
			case 1, 2:
				if nested {
					g.textSwitch("string(" + x + ")")
				}
			case 3, 4:
				y := g.variable(kRef1)
				if y == "" || g.Intn(2) == 0 {
					y = g.declare(kRef1, g.expr(kRef1, 0))
				}
				if g.Intn(2) == 0 {
					g.line("system(%s, %s)", y, x)
				} else {
					g.line("dep.System(uintptr(unsafe.Pointer(unsafe.SliceData(%s))), uintptr(unsafe.Pointer(%s)))", x, y)
				}
			default:
				g.line("%s = %s", x, g.expr(kBytes, 1))
			}
		}
	case 46:
		if x := g.variable(kStr); x != "" && nested {
			vars, loop := g.vars, g.loop
			y := g.name()
			g.line("for _, %s := range []byte(%s) {", y, x)
			g.line("\t_ = %s", y)
			g.line("\t%s = %s", x, g.expr(kStr, 0))
			g.loop = true
			g.block(1)
			g.vars, g.loop = vars, loop
			g.line("}")
		}
	case 47:
		x, y := g.variable(kName), g.variable(kTable)
		if x == "" || g.Intn(2) == 0 {
			x = g.declare(kName, "name{"+g.newText()+"}")
		}
		if y == "" {
			y = g.declare(kTable, g.expr(kTable, 1))
		}
		switch g.Intn(4) {
		case 0:
			g.line("%s.s = %s", x, g.expr(kStr, 1))
		case 1:
			g.line("delete(%s, %s)", y, x)
		default:
			g.line("%s = %s[%s]", g.place(), y, x)
		}
		if g.Intn(2) == 0 {
			g.line("%s.str = %s.s", g.variable(kNode), x)
		}
	case 48, 49:
		i := g.Intn(4)
		if i == 0 {
			g.line("dep.Keep0(%s)", g.expr(kStr, 1))
			break
		}
		x := g.variable(kRef1 + kind(i-1))
		if x == "" || g.Intn(2) == 0 {
			x = g.declare(kStr, g.newText())
			for k := range kind(i) {
				x = g.declare(kRef1+k, "&"+x)
			}
		}
		g.line(g.pick("dep.Keep%d(%s)", "dep.Set%d(%s)"), i, x)
	case 50, 51:
		// Only generic code connects y with x, which gets another value
		// while y is in use.
		x := g.variable(kNode)
		if g.Intn(2) == 0 {
			x = g.declare(kNode, "new(node)")
		}
		y := g.declare(kNode, g.carried(x))
		g.line("%s = %s", x, g.expr(kNode, 1))
		g.line(g.pick("%s.v = 1", "_ = %s.v"), y)
	case 52:
		g.containerStmt()
	case 53:
		k := g.pickKind([]kind{kNode, kStr, kAny, kStruct})
		if g.generic {
			k = kParam
		}
		if x, y := g.variable(k), g.variable(k); x != "" {
			g.line("swap[%s](&%s, &%s)", kindTypes[k], x, y)
		}
	case 54:
		if g.generic && nested {
			g.typeSwitch("any(" + g.variable(kParam) + ")")
		}
	case 55, 56:
		g.aliasStmt()
	case 57, 58:
		g.keyStmt()
	case 59, 60:
		if nested {
			g.rangeAssignStmt()
		}
	case 61, 62:
		g.moveStmt()
	case 63:
		g.wideStmt()
	case 64:
		g.recoverStmt()
	default:
		g.exchangeStmt()
	}
}

// aliasStmt writes statements after which storage is in use only through a
// word that does not have the type it was made with, or through a part of it.
func (g *generator) aliasStmt() {
	switch g.Intn(4) {
	case 0:
		x := g.declare(kSlice, "make([]*node, 2)")
		y := g.declare(kHalf, g.halfOf(x))
		g.line("%s = %s", x, g.expr(kSlice, 0))
		g.line("%s[1] = %s", y, g.expr(kNode, 1))
	case 1:
		k := g.pickKind([]kind{kIn, kOut})
		x := g.declare(kChan, "make(chan *node, 2)")
		y, z := g.declare(k, typedNil(k)), g.name()
		g.line("{")
		g.line("\tvar %s pipe", z)
		g.line("\t%s = %s", y, g.lend(k, "&"+z, "&"+z, x))
		g.line("}")
		g.line("%s = %s", x, g.expr(kChan, 0))
		if k == kIn {
			g.line("%s = poll(%s)", g.place(), y)
		} else {
			g.line("offer(%s, %s)", y, g.expr(kNode, 1))
		}
	case 2:
		x := g.declare(kConn, "newConn("+g.expr(kNode, 1)+")")
		y := g.declare(kServer, g.ownerOf(x))
		g.line("%s = %s", x, g.expr(kConn, 0))
		g.line("%s.log = %s", y, g.expr(kNode, 1))
	case 3:
		// One element has the address of z, and another one is changed.
		y, z := g.declare(kSlot, "slots(&"+g.variable(kNode)+")"), g.name()
		g.line("if coin {")
		g.line("\t%s := new(node)", z)
		if g.Intn(2) == 0 {
			g.line("\t%s = slots(&%s)", y, z)
		} else {
			g.line("\t_, %s = counted(&%s)", y, z)
		}
		g.line("\t%s.val = nil", y)
		g.line("}")
		g.line("%s = *%s.all[0].val", g.place(), y)
	}
}

// keyStmt writes statements after which only a map refers to the storage of a
// key. The statement that adds the key also changes the variable that has it.
func (g *generator) keyStmt() {
	k := g.pickKind([]kind{kNode, kNode, kStr, kAny, kCouple, kName})
	m := map[kind]kind{kNode: g.pickKind([]kind{kSet, kLinks}), kStr: kMap, kAny: kKeyed, kCouple: kPairs, kName: kTable}[k]
	var x, y string
	if m == kSet && g.Intn(3) == 0 {
		z := g.declare(kKeeper, "keeper{new(node), make(map[*node]bool)}")
		x, y = z+".k", z+".m"
	} else {
		x = g.declare(k, map[kind]string{
			kNode: "new(node)", kStr: g.newText(), kName: "name{" + g.newText() + "}",
			kAny:    g.pick("any(new(node))", "any("+g.newText()+")"),
			kCouple: g.pick("couple{new(node), nil}", "couple{nil, new(node)}"),
		}[k])
		y = g.declare(m, "make("+kindTypes[m]+")")
	}

	vars, elem := fmt.Sprintf("%s, %s[%s]", x, y, x), "true"
	if m != kSet {
		elem = g.expr(kNode, 1)
	}
	switch i := g.Intn(4); {
	case i == 0 && m == kSet:
		g.line("%s = %s", vars, g.checked())
	case i == 0 && m == kLinks:
		g.line("%s = twins(%s)", vars, g.expr(kNode, 1))
	case i <= 1 && g.depth < 3:
		o := m
		if m == kKeyed {
			o = g.pickKind([]kind{kKeyed, kMap, kLinks})
		}
		g.line("for %s = range %s {", vars, g.declare(o, g.entry(o, 0)))
		g.rangeBody()
	default:
		g.line("%s = %s, %s", vars, g.pick(typedNil(k), g.expr(k, 1)), elem)
	}
	if g.Intn(2) == 0 {
		g.line("%s = %s", x, typedNil(k))
	}

	z := g.name()
	g.line("for %s := range %s {", z, y)
	switch k {
	case kNode:
		g.line(g.pick("\t%s.v = 1", "\t"+g.place()+" = %s"), z)
	case kStr:
		g.line("\t%s.str = %s", g.variable(kNode), z)
	case kName:
		g.line("\t%s.str = %s.s", g.variable(kNode), z)
	case kAny:
		g.line("\t%s.any = %s", g.variable(kNode), z)
	case kCouple:
		g.line("\t%s = %s", g.place(), z+g.pick(".a", ".b"))
	}
	g.line("}")
}

// checked returns an expression with a node and a bool.
func (g *generator) checked() string {
	if x := g.variable(kAny); x != "" && g.Intn(2) == 0 {
		return x + ".(*node)"
	}
	if x := g.variable(kChan); x != "" && g.Intn(2) == 0 {
		return "<-" + x
	}
	if x := g.variable(kMap); x != "" && g.Intn(2) == 0 {
		return x + `["k"]`
	}
	return g.pick("peel("+g.expr(kNode, 1)+")", "taken("+g.expr(kElem, 1)+")")
}

// moveStmt writes statements after which only one place refers to storage. A
// function has copied the address there, but does not say so. If it promises to
// keep nothing, the storage may be in the frame, and no other statement can use
// the place.
func (g *generator) moveStmt() {
	n := g.variable(kNode)
	switch i := g.Intn(6); i {
	case 0, 1:
		x := g.declare(kRef1, "new(string)")
		y := g.declare(kPair, "dep.Pair{B: "+x+"}")
		z := y
		if i == 0 {
			g.line("%s.Move()", y)
		} else {
			z = g.name()
			g.line("var %s dep.Pair", z)
			g.line("dep.Transfer(&%s, &%s)", z, y)
		}
		g.line("%s.B = nil", y)
		g.line("*%s = %s", x, g.expr(kStr, 0))
		g.line("%s = %s", x, g.expr(kRef1, 0))
		g.line("%s.str = *%s%s", n, z, map[bool]string{true: ".A", false: ".B"}[z == y])
	case 2, 3:
		x := g.declare(kRef1, "new(string)")
		y, z := g.name(), g.declare(kLists, "dep.Lists{}")
		g.line("%s := []*string{nil, %s}", y, x)
		g.line("%s.A, %s.B = make([]*string, 1), %s", z, z, y)
		if i == 2 {
			g.line("%s.Cut()", z)
		} else {
			g.line("%s.Move()", z)
			g.line("%s.B[1], %s[1] = nil, nil", z, y)
		}
		g.line("%s.B = nil", z)
		g.line("*%s = %s", x, g.expr(kStr, 0))
		g.line("%s[0], %s = nil, nil", y, x)
		g.line("%s = nil", y)
		g.line("%s.str = *%s.A[0]", n, z)
	case 4:
		x := g.declare(kStr, g.newText())
		y := g.declare(kTexts, "dep.Texts{T: "+x+"}")
		g.line("%s.Move()", y)
		g.line(`%s.T = ""`, y)
		g.line("%s.str = %s + %s.str", n, x, n)
		g.line("%s = %s", x, g.expr(kStr, 0))
		g.line("%s.str = %s.S + %s.str", n, y, n)
	case 5:
		x := g.declare(kNode, "new(node)")
		y := g.declare(kArr, "[2]*node{"+x+", nil}")
		z := g.name()
		g.line("var %s [2]*node", z)
		g.line("between(%s[:], %s[:])", z, y)
		g.line("%s[0] = nil", y)
		g.line("%s.v = 1", x)
		g.line("%s = %s", x, g.expr(kNode, 0))
		g.line("%s[0].v = 1", z)
	}
}

// wideStmt writes statements after which only a field of a wide struct refers
// to a node.
func (g *generator) wideStmt() {
	k := g.pickKind([]kind{kWide, kWide, kWideRef})
	x := g.variable(k)
	if x == "" || g.Intn(2) == 0 {
		x = g.declare(k, map[kind]string{kWide: "wide{}", kWideRef: "new(wide)"}[k])
	}
	y := g.declare(kNode, "new(node)")
	switch g.Intn(3) {
	case 0:
		g.line("%s.tail = tail{%s, %s}", x, g.expr(kStr, 1), y)
	default:
		g.line("%s.tail.p = %s", x, y)
	}
	if g.Intn(3) == 0 {
		g.line("%s.tail.str = %s", x, g.newText())
	}
	g.line("%s.v = 1", y)
	g.line("%s = %s", y, g.expr(kNode, 0))
	switch g.Intn(4) {
	case 0:
		g.line("%s.v = 1", g.declare(kTail, x+".tail")+".p")
	case 1:
		if k == kWide {
			x = g.declare(kWide, x)
		}
		fallthrough
	default:
		g.line("%s.tail.p.v = 1", x)
	}
}

// recoverStmt writes a deferred function that uses the value of a panic.
func (g *generator) recoverStmt() {
	y := g.variable(kNode)
	g.line("defer func() {")
	g.line("\t%s, _ = recover().(*node)", y)
	g.line(g.pick("\t%s.v = 1", "\tglobal = %s", "\t_ = %s"), y)
	g.line("}()")
	x := g.declare(kNode, "new(node)")
	g.line("if coin {")
	g.line("\tpanic(%s)", g.pick(x, "&node{next: "+x+"}"))
	g.line("}")
}

// exchangeStmt writes a loop in which variables exchange their storage, and
// statements that use it afterwards. No other statement knows the variables, so
// that nothing shares the storage.
func (g *generator) exchangeStmt() {
	k := g.pickKind([]kind{kNode, kNode, kStr, kBytes, kAny})
	fresh := func() string {
		switch k {
		case kNode:
			return g.pick("new(node)", "&node{str: \"k\"}")
		case kBytes:
			return "[]byte(" + g.newText() + ")"
		case kAny:
			return g.pick("any(new(node))", "any("+g.newText()+")")
		}
		return g.newText()
	}
	declare := func(value string) string {
		x := g.name()
		g.line("var %s %s = %s", x, kindTypes[k], value)
		g.line("_ = %s", x)
		return x
	}
	x, y, z := declare(fresh()), declare(fresh()), declare(g.pick(fresh(), typedNil(k)))
	g.line("for coin {")
	g.depth++
	for range 1 + g.Intn(4) {
		switch g.Intn(8) {
		case 0, 1:
			g.line("%s, %s = %s, %s", x, y, y, x)
		case 2:
			g.line("%s, %s, %s = %s, %s, %s", x, y, z, y, z, x)
		case 3:
			g.line("%s, %s = %s, %s", x, y, y, fresh())
		case 4:
			g.line("if coin {")
			g.line("\t%s = %s", g.pick(x, y, z), fresh())
			g.line("}")
		case 5:
			g.line("if coin {")
			g.line("\t%s", g.pick("break", "continue"))
			g.line("}")
		case 6:
			g.line("%s = %s", z, g.pick(x, y))
		case 7:
			t := declare(x)
			g.line("%s = %s", x, y)
			g.line("%s = %s", y, t)
		}
	}
	g.depth--
	g.line("}")
	n := g.variable(kNode)
	g.line("if %s != nil {", n)
	g.depth++
	for _, v := range []string{x, y} {
		switch k {
		case kNode:
			g.line("if %s != nil {", v)
			g.line("\t%s.str += %s.str", n, v)
			g.line("}")
		case kStr:
			g.line("%s.str += %s", n, v)
		case kBytes:
			g.line("%s.str += string(%s)", n, v)
		case kAny:
			t, ok := g.name(), g.name()
			g.line("%s, %s := %s.(string)", t, ok, v)
			g.line("_ = %s", ok)
			g.line("%s.str += %s", n, t)
		}
	}
	g.depth--
	g.line("}")
	if k == kNode && g.named && g.Intn(3) == 0 {
		g.line("r = %s", g.pick(x, y, z))
	}
}

// containerStmt writes a statement that changes a generic container.
func (g *generator) containerStmt() {
	k := g.pickKind([]kind{kStack, kList, kRegistry})
	x := g.variable(k)
	if x == "" {
		x = g.declare(k, g.expr(k, 1))
	}
	switch y := g.expr(kNode, 1); k {
	case kStack:
		g.line(g.pick("%s.push(%s)", "%s.rotate(%s)", "%s.trade(%s)"), x, y)
	case kList:
		g.line("%s.add(%s)", x, y)
	case kRegistry:
		if g.Intn(3) == 0 {
			g.line(`%s.m["k"] = %s`, x, g.expr(kAny, 1))
		} else {
			g.line("%s.put(%s, %s)", x, g.expr(kStr, 0), y)
		}
	}
}

// newText returns a string expression that usually creates storage.
func (g *generator) newText() string { return `"x" + ` + g.variable(kNode) + ".str" }

// textSwitch writes a switch statement on a string.
func (g *generator) textSwitch(tag string) {
	g.line("switch %s {", tag)
	g.line("case %s:", g.pick(`"k"`, `"xy"`, `""`))
	g.block(1 + g.Intn(2))
	if x := g.variable(kStr); x != "" && g.Intn(2) == 0 {
		g.line("case %s:", x)
		g.block(1)
	}
	g.line("}")
}

func (g *generator) loopStmt() {
	switch g.Intn(5) {
	case 0:
		// Build a list whose nodes come from one site.
		x, first := g.name(), g.variable(kNode)
		g.line("for coin {")
		g.line("\t%s := new(node)", x)
		g.line("\t%s.next = %s", g.pick(x, first), g.pick(x, first))
		g.line("\t%s.v = 1", first)
		g.line("\t%s = %s", first, x)
		g.line(g.pick("\t%s.v = 1", "\t_ = %s"), x)
		g.line("}")
		return
	case 1:
		// Each iteration has its own x.
		x := g.name()
		g.line("for %s := %s; %s != nil; %s = %s {", x, g.variable(kNode), x, x, g.pick(x+".next", "new(node)"))
		vars, loop := g.vars, g.loop
		g.add(kNode, x)
		g.loop = true
		g.block(1 + g.Intn(3))
		g.line("\tif coin {")
		g.line("\t\tbreak")
		g.line("\t}")
		g.vars, g.loop = vars, loop
		g.line("}")
		return
	}
	g.line("for %s {", g.cond(1))
	loop := g.loop
	g.loop = true
	g.block(1 + g.Intn(4))
	g.loop = loop
	g.line("}")
}

func (g *generator) rangeStmt() {
	vars, loop := g.vars, g.loop
	defer func() { g.vars, g.loop = vars, loop }()
	x := g.name()
	kinds := []kind{kSlice, kArr, kMap, kChan}
	switch k := kinds[g.Intn(len(kinds))]; {
	case g.variable(k) == "":
		return
	case k == kChan:
		y := g.variable(k)
		g.line("close(%s)", y)
		if g.Intn(2) == 0 {
			g.line("for range %s {", y)
		} else {
			g.line("for %s := range %s {", x, y)
			g.line("\t_ = %s", x)
			g.add(kNode, x)
		}
	case g.Intn(3) == 0:
		// The body may change or end the variable.
		y := g.variable(k)
		g.line("for range %s {", y)
		if g.Intn(2) == 0 {
			g.line("\t%s = %s", y, g.expr(k, 0))
		}
	case k == kMap && g.Intn(2) == 0:
		g.line("for %s := range %s {", x, g.variable(k))
		g.line("\t_ = %s", x)
		g.add(kStr, x)
	default:
		g.line("for _, %s := range %s {", x, g.variable(k))
		g.line("\t_ = %s", x)
		g.add(kNode, x)
	}
	g.loop = true
	g.block(1 + g.Intn(2))
	g.line("}")
}

// rangeAssignStmt writes a range statement that assigns to variables that
// exist already.
func (g *generator) rangeAssignStmt() {
	k := g.pickKind([]kind{kStr, kChan, kMap, kLinks, kKeyed, kPairs, kSlice, kArr, kHalf})
	y := g.variable(k)
	switch i := g.Intn(5); {
	case i <= 1:
		// The assignment to the first variable changes the second one.
		x := g.declare(kStruct, "node{next: new(node)}")
		y := g.declare(kNode, "&"+x)
		g.line("for %s, %s.next = range %s {", y, y, g.declare(kLinks, g.entry(kLinks, 1)))
		g.rangeBody()
		g.line("%s = %s.next", g.place(), x)
		return
	case i == 2 && y == "":
		g.line("for %s = range 2 {", g.placeOf(kAny))
	case i == 3 && y == "":
		// The first assignment changes the element that is assigned next.
		y := g.name()
		g.line("%s := []any{%s, nil}", y, g.expr(kNode, 1))
		g.line("for %s[0], %s = range %s {", y, g.placeOf(kAny), y)
	case y == "":
		return
	case k == kChan:
		g.line("close(%s)", y)
		g.line("for %s = range %s {", g.placeOf(g.pickKind([]kind{kNode, kAny})), y)
	case k == kStr:
		g.line("for %s, %s = range %s {", g.pick("_", g.variable(kNode)+".v", g.placeOf(kAny)), g.placeOf(kAny), y)
	case k == kMap:
		g.line("for %s, %s = range %s {", g.placeOf(g.pickKind([]kind{kStr, kAny})), g.place(), y)
	case k == kLinks:
		g.line("for %s, %s = range %s {", g.placeOf(g.pickKind([]kind{kNode, kAny})), g.place(), y)
	case k == kKeyed:
		g.line("for %s, %s = range %s {", g.placeOf(kAny), g.place(), y)
	case k == kPairs:
		if x := g.variable(kCouple); x != "" {
			g.line("for %s, %s.a = range %s {", x, x, y)
		} else {
			g.line("for _, %s = range %s {", g.place(), y)
		}
	default:
		g.line("for %s, %s = range %s {", g.pick("_", g.variable(kNode)+".v", g.placeOf(kAny)), g.placeOf(g.pickKind([]kind{kNode, kNode, kAny})), y)
	}
	g.rangeBody()
}

// rangeBody writes the body of a range statement, and its end.
func (g *generator) rangeBody() {
	loop := g.loop
	g.loop = true
	g.block(1)
	if g.Intn(2) == 0 {
		g.line("\tbreak")
	}
	g.loop = loop
	g.line("}")
}

func (g *generator) typeSwitch(x string) {
	y := g.name()
	g.line("switch %s := %s.(type) {", y, x)
	kinds := []kind{kNode, kStr, kFun, kSlice, kStruct, kLink, kElem}
	if g.generic {
		kinds = append(kinds, kParam, kParam)
	}
	g.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
	kinds = slices.Compact(kinds)
	vars := g.vars
	for _, k := range kinds[:2] {
		g.line("case %s:", kindTypes[k])
		g.line("\t_ = %s", y)
		g.add(k, y)
		g.block(1 + g.Intn(2))
		g.vars = vars
	}
	g.line("%s", g.pick("default:", "case nil:"))
	g.line("\t_ = %s", y)
	g.add(kAny, y)
	g.block(1)
	g.vars = vars
	g.line("}")
}

func (g *generator) selectStmt() {
	vars := g.vars
	g.line("select {")
	x := g.name()
	g.line("case %s := <-%s:", x, g.variable(kChan))
	g.line("\t_ = %s", x)
	g.add(kNode, x)
	g.block(1)
	g.vars = vars
	switch g.Intn(4) {
	case 0:
		g.line("case %s <- %s:", g.variable(kChan), g.expr(kNode, 1))
		g.block(1)
	case 1:
		g.line("case %s = <-%s:", g.variable(kNode), g.variable(kChan))
		g.block(1)
	case 2:
		if y := g.variable(kSet); y != "" {
			x := g.variable(kNode)
			g.line("case %s, %s[%s] = <-%s:", x, y, x, g.variable(kChan))
			g.block(1)
		}
	}
	if g.Intn(4) != 0 {
		g.line("default:")
		g.block(1)
	}
	g.line("}")
}

// goDefer writes a go or defer statement with a function literal. The
// comment marks the end of a go statement for compiledProgram.
func (g *generator) goDefer() {
	if g.Intn(4) == 0 {
		g.line("go %s() // go", g.function(kAct))
		return
	}
	f := g.function(kAct)
	if g.Intn(3) == 0 {
		x := "recover()\n"
		if y := g.variable(kAny); y != "" && g.Intn(2) == 0 {
			x = y + " = recover()\n"
		}
		f = strings.Replace(f, "{\n", "{\n"+strings.Repeat("\t", g.depth+2)+x, 1)
	}
	g.line("defer %s()", f)
}
