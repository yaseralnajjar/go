// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestNestedGenericCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "cmp"
func Order[T ~int](a, b T) int { return cmp.Compare(a, b) }
func Add[T ~int](dst *T, by T) T { *dst += by; return *dst }
`)
	write(t, dir, "outer/outer.go", `package outer
import "example.org/check/leaf"
func Orders[T, U ~int](a, b T, c, d U) int {
	return leaf.Order(a,b)*3 + leaf.Order(c,d)
}
func Bump[T ~int](p *T, v T) T { return leaf.Add(p, v) }
`)
	write(t, dir, "main.go", `package main
import ("cmp"; "example.org/check/outer")
type A int
type B int
func main() {
	const low, high = A(-1<<63), A(1<<63-1)
	x := A(40)
	if outer.Orders(low,high,B(3),B(1)) != -2 || outer.Orders(B(4),B(4),A(1),A(2)) != -1 {return}
	if outer.Bump(&x, 2) != 42 || x != 42 {return}
	if !cmp.Less(uint64(0), ^uint64(0)) || cmp.Compare(high, high) != 0 {return}
	println("pass")
}
`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if len(flags) != 0 {
			checkNestedDictionaries(t, filepath.Join(dir, "app"))
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

// A and B have the same shape. Reading the linked words independently checks
// that each compiler-generated slot relocated to the right concrete dictionary.
func checkNestedDictionaries(t *testing.T, app string) {
	t.Helper()
	f, err := elf.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	table := make(map[string]elf.Symbol)
	for _, sym := range syms {
		table[sym.Name] = sym
	}
	for _, args := range [][2]string{{"main.A", "main.B"}, {"main.B", "main.A"}} {
		root := table["example.org/check/outer..dict.Orders["+args[0]+","+args[1]+"]"]
		if root.Size < 16 || int(root.Section) >= len(f.Sections) {
			t.Fatalf("missing dictionary for %v", args)
		}
		section := f.Sections[root.Section]
		if section.Flags&elf.SHF_WRITE != 0 {
			t.Fatalf("writable dictionary for %v", args)
		}
		var words [16]byte
		if _, err := section.ReadAt(words[:], int64(root.Value-section.Addr)); err != nil {
			t.Fatal(err)
		}
		for i, arg := range args {
			leaf := table["example.org/check/leaf..dict.Order["+arg+"]"]
			if got := f.ByteOrder.Uint64(words[8*i:]); leaf.Value == 0 || got != leaf.Value {
				t.Fatalf("dictionary %v word %d = %#x, want %s at %#x", args, i, got, arg, leaf.Value)
			}
		}
	}
}

func TestNestedGenericSharedRead(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func use[T ~int](p *T) T{return *p}
func outer[T ~int](p *T) T{return use(p)}
func main(){p:=cell();*p=21;q:=p;if outer(p)+*q==42{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestNestedGenericBorrowChecks(t *testing.T) {
	for _, tc := range []struct{ name, program, want string }{
		{"overlap", `func use[T ~int](x,y *T){*x+=*y}
func outer[T ~int](p *T){use(p,p)}
func main(){x:=1;outer(&x)}`, "overlapping exclusive borrows"},
		{"user dictionary-shaped arguments", `func use[T ~int](a,b *[1]uintptr,v T){a[0] = b[0]+uintptr(v)}
func outer[T ~int](p *[1]uintptr, v T){use(p,p,v)}
func main(){var p [1]uintptr;outer(&p,1)}`, "overlapping exclusive borrows"},
		{"moved argument", `func cell()*int{return new(int)}
func use[T ~int](p *T) T{return *p}
func outer[T ~int](p *T) T{return use(p)}
func main(){p:=cell();ch:=make(chan *int,1);ch<-p;_=outer(p)}`, "expected a live owner"},
		{"write through nested call", `func use[T ~int](p *T) T{*p++;return *p}
func outer[T ~int](p *T) T{return use(p)}
func main(){p:=new(int);q:=p;_=outer(p);_=*q}`, "overlapping exclusive borrows"},
		{"function value", `func value[T ~int](x T) T{return x}
func indirect[T ~int](x T) T {f:=value[T];return f(x)}
func main(){_=indirect(2)}`, "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.program)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestNestedGenericEffects(t *testing.T) {
	for _, depth := range []int{1, 3, 5} {
		for _, effect := range []struct {
			name, body string
			added      int
		}{
			{"read", "", 0}, {"write-left", "*p += 1;", 1},
			{"write-right", "*q += 2;", 2}, {"write-both", "*p += 1; *q += 2;", 3},
		} {
			for _, alias := range []bool{false, true} {
				t.Run(fmt.Sprintf("depth%d/%s/alias%t", depth, effect.name, alias), func(t *testing.T) {
					dir := setup(t)
					var source strings.Builder
					fmt.Fprintf(&source, "package main\nfunc leaf[T ~int](p,q *T) T {%s return *p+*q}\n", effect.body)
					target := "leaf"
					for i := range depth {
						next := fmt.Sprintf("relay%d", i)
						fmt.Fprintf(&source, "func %s[T ~int](p,q *T) T {return %s(p,q)}\n", next, target)
						target = next
					}
					arg, sum := "&y", 12+effect.added
					if alias {
						arg, sum = "&x", 8+2*effect.added
					}
					fmt.Fprintf(&source, "func main(){x:=4;y:=8;_=y;if %s(&x,%s)==%d{println(\"pass\")}}", target, arg, sum)
					write(t, dir, "main.go", source.String())
					if alias && effect.added != 0 {
						if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
							t.Fatalf("want overlapping borrow diagnostic: %v\n%s", err, out)
						}
						return
					}
					compareOutputs(t, dir, "pass\n")
				})
			}
		}
	}
}

func TestNestedGenericMethodDispatch(t *testing.T) {
	const types = `package main
type A int
type B int
func (A) Score(v int) int { return v+1 }
func (B) Score(v int) int { return v+2 }
`
	dir := setup(t)
	write(t, dir, "main.go", types+`func main(){
		if A(0).Score(40) == 41 && B(0).Score(40) == 42 { println("pass") }
	}`)
	compareOutputs(t, dir, "pass\n")

	for _, tc := range []struct{ name, methods, constraint, args, body, main string }{
		{"scalar", "", "Score(int) int", "v int", "return x.Score(v)", "leaf(A(0),40)==41 && leaf(B(0),40)==42"},
		{"write", `func (A) ScorePtr(p *int) int { *p += 1; return *p }
func (B) ScorePtr(p *int) int { return *p }`, "ScorePtr(*int) int", "v *int", "return x.ScorePtr(v)", "leaf(B(0),&v)==40 && leaf(A(0),&v)==41 && v==41"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := fmt.Sprintf(`%s
%s
type C interface { ~int; %s }
//line dispatch.go:100
func call[T C](x T, %s) int { %s }
func leaf[T C](x T, %s) int { return call(x, v) }
func main(){v:=40; _=v; if %s {println("pass")}}
`, types, tc.methods, tc.constraint, tc.args, tc.body, tc.args, tc.main)
			write(t, dir, "main.go", src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("ordinary dispatch: %v %q", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "dispatch.go:100: ownership: calls must target a checked function directly") {
					t.Fatalf("want rejection at method dispatch %v: %v\n%s", flags, err, out)
				}
			}
		})
	}
}

// Exercise all five alias partitions for three parameters. Each actual is
// a named scalar, so the expected borrow conflicts follow from its name.
func TestNestedGenericEffectPositions(t *testing.T) {
	for i, writeStmt := range []string{"", "*p += 1", "*q += 1", "*r += 1"} {
		for _, actual := range []string{"xyz", "xxy", "xyx", "yxx", "xxx"} {
			t.Run(fmt.Sprintf("writer%d/%s", i, actual), func(t *testing.T) {
				dir := setup(t)
				values := map[byte]int{'x': 2, 'y': 4, 'z': 8}
				var conflict bool
				if i != 0 {
					dst := actual[i-1]
					conflict = strings.Count(actual, string(dst)) > 1
					values[dst]++
				}
				sum := values[actual[0]] + values[actual[1]] + values[actual[2]]
				write(t, dir, "main.go", fmt.Sprintf(`package main
func leaf[T ~int](p,q,r *T) T { %s; return *p + *q + *r }
func relay[T ~int](p,q,r *T) T { return leaf(p,q,r) }
func main(){ x:=2; y:=4; z:=8; if relay(&%c,&%c,&%c)==%d && x==%d && y==%d && z==%d {println("pass")} }
`, writeStmt, actual[0], actual[1], actual[2], sum, values['x'], values['y'], values['z']))
				if conflict {
					if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
						t.Fatalf("want overlapping borrow diagnostic: %v\n%s", err, out)
					}
					return
				}
				compareOutputs(t, dir, "pass\n")
			})
		}
	}
}
