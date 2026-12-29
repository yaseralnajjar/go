// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// claimsSource has functions with a comment that lists the calls of the runtime
// that count claims, in the order of the code. Nothing is inlined.
const claimsSource = `package p

import "unsafe"

type node struct {
	next *node
	v    int
}

type large struct {
	a [2]*node
	n int
}

var global *node

var number *int

func use(n *node) int { return n.v } //

// Nobody knows what a function does that writes to a global.
func effect() { number = nil } // ownstore

func useAny(n *node) int { //
	effect()
	return n.v
}

// A claim that a function gets moves to its caller.
func fresh(v int) *node { return &node{v: v} } //

func passed() *node { return fresh(1) } //

// Arguments are lent, also to functions that only read them.
func argument(n *node) int { return use(n) } //

// A result is given up after its last use.
func result() int { return use(fresh(1)) } // ownrelease

func unused() { fresh(1) } // ownrelease

// A loan needs no claim unless something can end it.
func loan(n *node) int { return n.next.next.v } //

func loanInCall(n *node) int { return useAny(n.next) } // ownretain ownrelease

func loanOverCall(n *node) int { // ownretain ownrelease
	p := n.next
	effect()
	return p.v
}

func loanInQuietCall(n *node) int { return use(n.next) } //

func loanOverQuietCall(n *node) int { //
	p := n.next
	use(n)
	return p.v
}

// A parameter is a loan that nothing ends.
func loanOrParameter(n, m *node, first bool) int { //
	if first {
		n = m
	}
	effect()
	return n.v
}

// Only one of the two has a claim to give up.
func loanOrNew(n *node, own bool) int { // ownrelease
	if own {
		n = fresh(1)
	}
	effect()
	return n.v
}

func storesLoanOrNew(n, m *node, own bool) { // ownretain ownput
	if own {
		n = fresh(1)
	}
	m.next = n
}

// A returned loan can stay one if the caller knows the function.
func usesReturned(n *node) int { return use(returned(n)) } //

func usesReturnedOverCall(n *node) int { // ownretain ownrelease
	p := returned(n)
	effect()
	return p.v
}

func usesReturnedOfNew() int { return use(returned(fresh(1))) } // ownrelease

func usesReturnedOfUnknown(f func(*node) *node, n *node) int { return use(f(n)) } // ownrelease

// A function that can panic ends no loans with that.
func usesReturnedOverPanic(n *node, i int) int { return choose(returned(n), i).v } //

func choose(n *node, i int) *node { // ownretain ownretain
	switch i {
	case 0:
		return n
	case 1:
		return global
	case 2:
		return nil
	}
	panic("no such case")
}

// A variable that is only read and written needs no memory.
func words(n *node) int { //
	l := &large{n: 1}
	l.a[0] = n.next
	l.a[1] = l.a[0].next
	return l.a[1].v + l.n
}

// A returned loan is a claim for the caller.
func returned(n *node) *node { return n.next } // ownretain

func parameter(n *node) *node { return n } // ownretain

// A store takes over the claim of a result.
func store(n *node) { n.next = fresh(1) } // ownput

func storeLoan(n, m *node) { n.next = m } // ownstore

func clears(n *node) { n.next = nil } // ownstore

func toGlobal() { global = fresh(1) } // ownput

// The words of a new object are zero.
func initial() *node { return &node{next: fresh(1)} } //

func initialLoan(n *node) *node { return &node{next: n} } // ownretain

// The object that holds the slot of a loan stays until the loan ends.
func keeps() int { return fresh(1).next.v } // ownrelease

// Variables of the frame that are memory.
func frame(l *large) int { // ownmove ownrelease ownrelease
	x := *l
	effect()
	return x.a[l.n].v
}

func manySlots(l *[5]*node, i int) int { // ownmove owndropframe
	x := *l
	effect()
	return x[i].v
}

func itself(values []large) (n int) { // ownmove ownmove ownrelease ownrelease ownrelease ownrelease
	var best large
	for i := range values {
		c := values[i]
		p := &best
		if c.n > p.n {
			p = &c
		}
		best = *p
	}
	return best.n
}

// The function overwrites the parameter before it uses it.
func overwritten(n *node) *node { // ownretain ownrelease
	n = nil
	set(&n)
	return n
}

func set(p **node) { *p = global } // ownstore

// The object stays until its address is a pointer again, as with
// reflect.Value.Pointer.
func address(n *node) uintptr { return uintptr(unsafe.Pointer(n)) } //

func converted() int { // ownretain ownrelease ownrelease
	return (*node)(unsafe.Pointer(address(fresh(1)))).v
}

// Any calculation can lead to another address in the object.
func rounded(a uint) *node { //
	return (*node)(unsafe.Pointer(uintptr(unsafe.Pointer(fresh(1))) >> a << a))
}

// Nobody can say which of the two objects must stay, so neither is given up.
func either(n *node, first bool) int { // ownretain ownretain ownretain ownrelease
	a := uintptr(unsafe.Pointer(n.next))
	if first {
		a = uintptr(unsafe.Pointer(global))
	}
	effect()
	return (*node)(unsafe.Pointer(a)).v
}

func oneOfThree(l *large, i int) int { // ownretain ownretain ownretain ownretain ownrelease
	var a uintptr
	switch i {
	case 0:
		a = uintptr(unsafe.Pointer(l.a[0]))
	case 1:
		a = uintptr(unsafe.Pointer(l.a[1]))
	default:
		a = uintptr(unsafe.Pointer(global))
	}
	effect()
	return (*node)(unsafe.Pointer(a)).v
}

// A number that nothing makes a pointer of does not keep the objects.
func number2(l *large) int { //
	return hash(uintptr(unsafe.Pointer(l.a[0]))*31 + uintptr(unsafe.Pointer(l.a[1])))
}

func hash(h uintptr) int { effect(); return int(h) } //

// The argument of a system call stays, for which a loan is enough.
func system(n *node) { syscall(uintptr(unsafe.Pointer(n))) } //

func systemNew() { syscall(uintptr(unsafe.Pointer(fresh(1)))) } // ownrelease

//go:uintptrescapes
func syscall(p uintptr) {} //

// A range over large elements has the position as an integer, and copies each
// element.
func positions(n *lists) (sum int) { // ownretain ownmove ownrelease ownrelease ownrelease
	for _, l := range n.all {
		effect()
		sum += l.n
	}
	return sum
}

type lists struct{ all []large }

// The elements can be in a frame, where the runtime cannot find the pointers.
func clearSlice(s []large) { clear(s) } // ownclear

func clearNumbers(s []int) { clear(s) } //

func extend(s []*node, n int) []*node { // ownclear ownretain ownretain
	return append(s, make([]*node, n)...)
}
`

// claimCalls compiles src and returns the runtime calls that count claims for
// each function.
func claimCalls(t *testing.T, src, setting string) map[string][]string {
	t.Helper()
	out, err := compile(t, filepath.Join(t.TempDir(), "x.o"), setting, "-p=p", "-l", "-S", writeSource(t, src))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	m := make(map[string][]string)
	var fn string
	text := regexp.MustCompile(`^p\.(\w+) STEXT`)
	call := regexp.MustCompile(`\tCALL\truntime\.(own\w+)\(SB\)`)
	for line := range strings.Lines(out) {
		if s := text.FindStringSubmatch(line); s != nil {
			fn = s[1]
			m[fn] = nil
		} else if s := call.FindStringSubmatch(line); s != nil {
			m[fn] = append(m[fn], s[1])
		}
	}
	return m
}

// TestClaims checks where compiled code claims objects and gives them up.
func TestClaims(t *testing.T) {
	got := claimCalls(t, claimsSource, "-d=ownclaims=1,ownpaths=none,ssa/check/on")
	n := 0
	for _, s := range regexp.MustCompile(`(?m)^func (\w+)\(.*//(.*)$`).FindAllStringSubmatch(claimsSource, -1) {
		n++
		want := strings.Fields(s[2])
		calls, ok := got[s[1]]
		if !ok {
			t.Errorf("%s: no code", s[1])
		} else if !slices.Equal(calls, want) {
			t.Errorf("%s: calls %q, want %q", s[1], calls, want)
		}
	}
	if n < 20 {
		t.Errorf("only %d functions have a comment", n)
	}

	// The other setting claims every loan, and moves no claims.
	every := claimCalls(t, claimsSource, "-d=ownclaims=2,ownpaths=none,ssa/check/on")
	for fn, want := range map[string][]string{
		"loan":  {"ownretain", "ownretain", "ownrelease", "ownrelease"},
		"store": {"ownstore", "ownrelease"},
	} {
		calls := slices.Sorted(slices.Values(every[fn]))
		if slices.Sort(want); !slices.Equal(calls, want) {
			t.Errorf("%s: calls %q with -d=ownclaims=2, want %q", fn, calls, want)
		}
	}

	// Without the setting nothing is counted.
	for fn, calls := range claimCalls(t, claimsSource, "-d=ownclaims=0") {
		if len(calls) > 0 {
			t.Errorf("%s: calls %q without the setting", fn, calls)
		}
	}
}

// The comments say what the compiler finds out about the objects that a function makes:
// the offsets of the pointers that say to what other object it belongs, with a question
// mark if they only count when that is in a family, and "anchor" if it can start one.
const pathsSource = `package p

// A connection and its reader refer to each other. The server has a collection of them, and
// is their parent, since they have nothing else that can be in a family.
type server struct {
	conns map[*conn]bool
	log   *buffer
}

type conn struct {
	srv *server
	r   *reader
	n   int
}

type reader struct {
	n int
	c *conn
}

func newServer() *server { return new(server) } // server anchor
func newConn(s *server) *conn { return &conn{srv: s} } // conn 8 0? child anchor
func newReader(c *conn) *reader { return &reader{c: c} } // reader 8 anchor

// A child can have an interface.
type hub struct{ peers []*peer }

type peer struct {
	hub *hub
	in  input
}

func newHub() *hub { return new(hub) } // hub anchor
func newPeer(h *hub) *peer { return &peer{hub: h} } // peer 0? 16? child

// But not one that it implements itself. Others can refer to it by theirs, and need it as the
// owner of their family.
type hose struct{ taps []*tap }

type tap struct {
	hose *hose
	in   input
}

func (t *tap) read() {}

func newHose() *hose { return new(hose) } //
func newTap(h *hose) *tap { return &tap{hose: h} } // tap 16?

// Nothing leads back to a buffer from its bytes.
type buffer struct {
	b    []byte
	next *struct{ n int }
}

func newBuffer() *buffer { return new(buffer) } //

// What an interface refers to is only known at run time.
type wrapper struct {
	n int
	r input
	e error
	x any
}

type input interface{ read() }

func newWrapper(r input) *wrapper { return &wrapper{r: r} } // wrapper 16?

// It can lead back to a type that implements it.
type source struct{ w *wrapper }

func (s *source) read() {}

func newSource() *source { return new(source) } // source anchor

// A structure in another one has the paths of both.
type inner struct{ up *outer }

type outer struct {
	n int
	inner
	call func()
}

func newOuter() *outer { return new(outer) } // outer 8 16? anchor

// Elements of a slice belong to a tree if they lead back.
type tree struct {
	up   *tree
	kids []*tree
}

func newTree(up *tree) *tree { return &tree{up: up} } // tree 0 anchor

type leaf struct{ t *tree }

func newLeaf(t *tree) *leaf { return &leaf{t} } // leaf 0?

// The elements of a map or slice can lead back by an interface.
type registry struct{ handlers map[string]input }

func newRegistry() *registry { return new(registry) } // registry anchor

type handler struct {
	n int
	r *registry
}

func newHandler(r *registry) *handler { return &handler{r: r} } // handler 8?

// Inputs can wrap each other. The outer one can be between two objects of a cycle.
type buffered struct{ in input }

type limited struct {
	n int
	b *buffered
}

func (b *buffered) read() {}
func (l *limited) read()  {}

func newBuffered(in input) *buffered { return &buffered{in} } // buffered 8?
func newLimited(b *buffered) *limited { return &limited{b: b} } // limited 8? anchor

// Such a pointer most likely leads to a field of another object.
type sticky struct {
	n    int
	err  *error
	size *int
}

func newSticky(err *error) *sticky { return &sticky{err: err} } // sticky 8? 16?

// The runtime chooses if there are many.
type joined struct{ a, b, c, d, e, f input }

func newJoined() *joined { return new(joined) } // joined 8? 24? 40? 56? 72? 88?
`

// TestClaimPaths checks which objects the compiler makes members of families, and which of
// their fields are paths.
func TestClaimPaths(t *testing.T) {
	out, err := compile(t, filepath.Join(t.TempDir(), "x.o"), "-d=ownclaims=1,ssa/writebarrier/debug=1", "-p=p", "-l", writeSource(t, pathsSource))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]string{}
	for _, s := range regexp.MustCompile(`claims: (\w+) joins, paths \[(.*?)\], not set \[.*?\], weak 0x(\w+)`).FindAllStringSubmatch(out, -1) {
		weak, err := strconv.ParseUint(s[3], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		desc := []string{s[1]}
		for _, path := range strings.Fields(s[2]) {
			off, err := strconv.Atoi(path)
			if err != nil {
				t.Fatal(err)
			}
			if weak>>(off/8)&1 != 0 {
				path += "?"
			}
			desc = append(desc, path)
		}
		if weak>>61&1 != 0 {
			desc = append(desc, "child")
		}
		if weak>>63 != 0 {
			desc = append(desc, "anchor")
		}
		got[s[1]] = strings.Join(desc, " ")
	}
	for _, s := range regexp.MustCompile(`(?m)^func new\w+\(.*\*(\w+) \{.*// ?(.*)$`).FindAllStringSubmatch(pathsSource, -1) {
		if got[s[1]] != s[2] {
			t.Errorf("%s: %q, want %q", s[1], got[s[1]], s[2])
		}
		delete(got, s[1])
	}
	if len(got) > 0 {
		t.Errorf("more members: %q\n%s", got, out)
	}
}

// TestClaimsSameCode checks that the code does not depend on the order in which
// functions happen to be compiled, although a function uses what the compiler has
// found out about others.
func TestClaimsSameCode(t *testing.T) {
	src := []byte(`package p
type node struct { next *node; v int }
type getter interface { get(*node) *node }
var global *node
var numbers []int
`)
	const n = 100
	for i := range n {
		// The backend finds out which method the first two functions call. With one
		// worker, the method has been compiled before one of them. With several it
		// often has not, since it is long.
		src = fmt.Appendf(src, `
type t%[1]d struct{}
func before%[1]d(n *node) int {
	var g getter = t%[2]d{}
	g = t%[1]d{}
	p := known%[2]d(n)
	return g.get(n).v + p.v
}
func after%[2]d(n *node) int {
	var g getter = t%[1]d{}
	g = t%[2]d{}
	p := known%[1]d(n)
	return g.get(n).v + p.v
}
func (t%[1]d) get(n *node) *node {
	k := n.v
	%[3]s
	if k == 0 { return n }
	return n.next
}
func known%[1]d(n *node) *node { return n.next }
func loud%[1]d(n *node) *node { p := known%[2]d(n); global = p; return p }
`, i, (i+1)%n, strings.Repeat("if n.next.v > k { k -= n.next.next.v }; ", 50))
	}
	file := writeSource(t, string(src))
	var want []byte
	for i := range 6 {
		obj := filepath.Join(t.TempDir(), "x.o")
		if out, err := compile(t, obj, "-d=ownclaims=1", "-p=p", fmt.Sprintf("-c=%d", min(i*3+1, 4)), file); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		got, err := os.ReadFile(obj)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = got
			if n := bytes.Count(got, []byte("·lent")); n < 100 {
				t.Errorf("only %d names of functions that lend their results", n)
			}
		} else if !bytes.Equal(got, want) {
			t.Fatal("the object files with one worker and with several differ")
		}
	}
}

// TestClaimsRun runs the programs in testdata/claims. Each has one topic, checks
// its own results, and fails if its rounds leave objects behind.
func TestClaimsRun(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the standard library")
	}
	dir := filepath.Join("testdata", "claims")
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no programs: %v", err)
	}
	// Without optimization and inlining, waiting functions keep more than they use,
	// which some of the programs do not expect.
	plain := buildMode{claimed.tags, claimed.setting + " -N -l"}
	// It must be safe to take any fields as paths of families.
	anyPaths := buildMode{claimed.tags, claimed.setting + ",ownpaths=all"}
	somePaths := buildMode{claimed.tags, claimed.setting + ",ownpaths=random1"}
	only := map[buildMode][]string{
		plain:     {"closures.go", "fa_vars.go", "fork.go", "panics.go", "reflection.go", "ru_nested.go"},
		anyPaths:  {"fa_model.go"},
		somePaths: {"fa_model.go"},
	}
	for _, mode := range []buildMode{claimed, claimedAll, plain, anyPaths, somePaths} {
		for _, file := range files {
			file = filepath.Base(file)
			if list := only[mode]; list != nil && !slices.Contains(list, file) {
				continue
			}
			t.Run(strings.TrimSuffix(file, ".go")+"/"+mode.setting, func(t *testing.T) {
				exe := filepath.Join(t.TempDir(), "x.exe")
				buildAll(t, mode, dir, "-o="+exe, file)
				defer os.Remove(exe)
				run := func(debug string) (string, error) {
					cmd := testenv.Command(t, exe)
					cmd.Env = append(cmd.Environ(), "GODEBUG="+debug)
					out, err := cmd.CombinedOutput()
					return string(out), err
				}
				for _, debug := range []string{"", "clobberfree=1"} {
					out, err := run(debug)
					if err == nil {
						t.Logf("GODEBUG=%s:\n%s", debug, out)
						continue
					}
					first, last := out, ""
					if len(out) > 8000 {
						first, last = out[:4000], "\n...\n"+out[len(out)-4000:]
					}
					t.Errorf("GODEBUG=%s: %v\n%s%s", debug, err, first, last)
					if strings.Contains(out, "objects stay behind") {
						// Find out where they come from.
						out, _ := run("memprofilerate=1")
						t.Logf("%.8000s", out)
						break
					}
				}
			})
		}
	}
}
