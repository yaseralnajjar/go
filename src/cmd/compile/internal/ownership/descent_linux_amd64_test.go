// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecreasingRecursion(t *testing.T) {
	for _, tc := range []struct{ name, code, check string }{
		{"base work", `func walk(n int)int{if n<=0{x:=n+1;return x+2};return 1+walk(n-1)}`, `walk(11)==14&&walk(-2)==1`},
		{"stride", `func walk(seed int,n uint8)int{if n<3{return seed};return walk(seed+1,n-3)}`, `walk(1,255)==86&&walk(2,2)==2`},
		{"signed", `func walk(n int8)int{if n<=1{return int(n)};return 1+walk(n-2)}`, `walk(-128)==-128&&walk(127)==64`},
		{"shift", `func depth(n uint64)int{if n==0{return 0};return 1+depth(n>>1)}`, `depth(0)==0&&depth(^uint64(0))==64`},
		{"divide", `func digits(base int,n int)int{if n<10{return base};return digits(base+1,n/10)}`, `digits(1,1234567)==7&&digits(1,0)==1`},
		{"binary tree", `func leaves(n int)int{if n<=1{return 1};return leaves(n/2)+leaves(n>>1)}`, `leaves(4096)==4096`},
		{"different positions", `func first(sum,n uint)uint{if n<2{return sum};return second(n-2,sum+1)}
		func second(n,sum uint)uint{if n==0{return sum};return first(sum+1,n>>1)}`, `first(0,10)==4`},
		{"local stride", `func walk(n int)int{if n<3{return n};a:=n;b:=a-3;next:=b;return 1+walk(next)}`, `walk(20)==8&&walk(-2)==-2`},
		{"local step", `func walk(n uint)uint{if n<2{return n};stride:=uint(2);next:=n-stride;return 1+walk(next)}`, `walk(19)==10`},
		{"parent", `func depth(n uint64)int{if n==0{return 0};return 1+depth((n-1)/2)}`, `depth(1)==1&&depth(15)==4&&depth(^uint64(0))==64`},
		{"half minus one", `func depth(n int)int{if n<2{return 0};return 1+depth(n/2-1)}`, `depth(-1)==0&&depth(2)==1&&depth(8)==2`},
		{"intermediates", `func depth(n uint8)int{if n<6{return 0};x:=n/3;y:=x-2;z:=y>>1;return 1+depth(z)}`, `depth(6)==1&&depth(42)==2`},
		{"two paths", `func size(n uint)int{if n==0{return 0};return 1+size((n-1)>>1)+size(n/2)}`, `size(0)==0&&size(1024)==1024`},
		{"shared step", `func walk(n uint)uint{if n<2{return 1};half:=n>>1;return walk(half)+walk(half)}`, `walk(256)==256`},
		{"local mutual", `func first(n uint)uint{if n==0{return 0};q:=n-1;return second(1,q)}
		func second(k,n uint)uint{if n==0{return k};v:=n/2;return k+first(v)}`, `first(15)==4`},
		{"two edges", `func fib(n uint)uint{if n<2{return n};return fib(n-1)+fib(n-2)}`, `fib(20)==6765`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code+"\nfunc main(){if "+tc.check+`{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectNonDecreasing(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"division then subtraction", `if n==0{return 0};return walk(a,n/2-1)`},
		{"inner underflow", `if n<2{return 0};return walk(a,(n-3)/2)`},
		{"middle underflow", `if n<5{return 0};x:=n/3;y:=x-2;return walk(a,y>>1)`},
		{"sum overflow", `if n<2{return 0};return walk(a,(n-^uint(0))-1)`},
		{"product overflow", `if n<2{return 0};return walk(a,n/(1<<63)-2)`},
		{"shift overflow", `if n<2{return 0};return walk(a,(n>>64)-1)`},
		{"changed intermediate", `if n<2{return 0};x:=n/2;x=0;return walk(a,x-1)`},
		{"local underflow", `if n<2{return 0};v:=n-3;return walk(a,v)`},
		{"changed step", `if n<2{return 0};k:=uint(1);k=a;return walk(a,n-k)`},
		{"changed source", `if n<2{return 0};x:=n;x=a;return walk(a,x-1)`},
		{"reassigned copy", `if n<2{return 0};x:=n-1;y:=x;y=n;return walk(a,y)`},
		{"address taken", `if n<2{return 0};x:=n-1;ptr:=&x;*ptr=n;return walk(a,x)`},
		{"second local edge", `if n<2{return 0};x:=n-1;y:=n;return walk(a,x)+walk(a,y)`},
		{"narrowed copy", `if n<2{return 0};x:=uint8(n-1);y:=uint(x);return walk(a,y)`},
		{"underflow", `if n<2{return 0};return walk(a,n-3)`},
		{"zero stride", `if n<2{return 0};return walk(a,n-0)`},
		{"zero shift", `if n<2{return 0};return walk(a,n>>0)`},
		{"unit divisor", `if n<2{return 0};return walk(a,n/1)`},
		{"variable shift", `if n<2{return 0};return walk(a,n>>a)`},
		{"wrong parameter", `if n<2{return 0};return walk(n-1,a)`},
		{"write", `if n<2{return 0};n=a;return walk(a,n-2)`},
		{"base side effect", `if n<2{a=walk(a,n-2);return a};return walk(a,n/2)`},
		{"base falls through", `if n<2{a+=n};return walk(a,n-2)`},
		{"base call", `if n<2{return walk(a,n-2)};return walk(a,n/2)`},
		{"second edge", `if n<2{return 0};return walk(a,n/2)+walk(a,n-3)`},
		{"zero guard", `if n<1{return 0};return walk(a,n-2)`},
		{"different source", `if n<2{return 0};return walk(a,a/2)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc walk(a,n uint)uint{"+tc.code+"}\nfunc main(){_=walk(1,42)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "unbounded call chain") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("missing descent rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestRecursiveStrideRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(total int,n uint)int{
 if n<2{return total}
 p:=leaf.New(int(n))
 v:=sum(total,n-2)
 return v+p[0]
}
func main(){if sum(1,9)==25{println("pass")}}`)
	const page = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", ownershipabi.MaxStackGrowth+ownershipabi.MinStackGrowth, page, page, page, page)
	}
}

func TestRecursiveStrideWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func walk(p *int,n int)int{
 if n<2{return *p}
 var frame [128]int
 frame[37]=n
 v:=walk(&frame[37],n-2)
 return v+*p+frame[37]
}
func worker(c chan int){x:=0;c<-walk(&x,800)}
func main(){c:=make(chan int);go worker(c);if <-c==320800{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

// Force the slow path to count executed checks, then restore the real
// limit and require zero slow calls on the same inputs. The leaves of a
// branching recursion returning a literal or a parameter have no successor.
// A tail jump (sum) needs no new frame. A pending subtraction (difference)
// or a call to a different function still needs the check on every entry.
func TestRecursiveCheckPlacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func nLeaves(n int)int{if n<=1{return 1};return nLeaves(n/2)+nLeaves(n/2)}
func sum(n,x int)int{if n<=0{return x};return sum(n-1,x+n)}
func difference(n,x int)int{if n<=0{return x};return n-difference(n-1,x+n)}
func weight(n,x int)int{if n<=1{return x};return weight(n/2,x)+weight(n/2,x+1)}
//go:noinline
func answer()int{return 42}
func fallback(n int)int{if n<=0{return answer()};return fallback(n-1)+fallback(n-1)}
func main(){
	if nLeaves(8)!=8{return}
	println("tree")
	if sum(3,0)!=6{return}
	println("sum")
	if difference(3,0)!=-4{return}
	println("difference")
	if weight(4,1)!=8{return}
	println("weight")
	if fallback(2)!=168{return}
	println("call")
}`)
	const file = "ownership_linux_amd64.go"
	src := filepath.Join(testenv.GOROOT(t), "src", "runtime", file)
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	const entry = "func ownershipStackCheck() {"
	if strings.Count(string(data), entry) != 1 {
		t.Fatal("missing stack check")
	}
	const guard = "gp.stackguard1 = lo + budget.step"
	if strings.Count(string(data), guard) != 1 {
		t.Fatal("missing recursive limit")
	}
	for _, tc := range []struct{ name, limit, want string }{
		{"slow", "gp.stackguard1 = ^uintptr(0)", "+++++++tree\nsum\n++++difference\n+++weight\n+++++++call\n"},
		{"fast", guard, "tree\nsum\ndifference\nweight\ncall\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srcText := strings.Replace(string(data), guard, tc.limit, 1)
			work := t.TempDir()
			write(t, work, file, strings.Replace(srcText, entry, entry+`ownershipWrite("+");`, 1))
			config, err := json.Marshal(map[string]map[string]string{"Replace": {src: filepath.Join(work, file)}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, work, "checks.json", string(config))
			overlay := "-overlay=" + filepath.Join(work, "checks.json")
			for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != tc.want {
					t.Fatalf("checks %v: %v %q, want %q", flags, err, out, tc.want)
				}
				if tc.limit == guard {
					checkRecursiveRefresh(t, flags)
				}
			}
		})
	}
}

// A stale limit after growth would send the second descent back through
// the slow path even though the first one opened enough stack pages.
func checkRecursiveRefresh(t *testing.T, flags []string) {
	t.Helper()
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){
	x:=0
	for range 2{
		if walk(4096,&x)!=16781312{return}
		println("done")
	}
}`)
	if out, err := build(t, dir, flags...); err != nil {
		t.Fatalf("build %v: %v %s", flags, err, out)
	}
	out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
	checks, after, ok := strings.Cut(string(out), "done\n")
	if err != nil || !ok || len(checks) == 0 || len(checks) > 16 || strings.Trim(checks, "+") != "" || after != "done\n" {
		t.Fatalf("repeated descent %v: %v %.90q", flags, err, out)
	}
}

// Vary the number of live arguments across the internal ABI register
// boundary. Spills change the alignment of the guard and its slow call.
// Each function has two successors and a constant-time base case.
func TestRecursiveGuardAlignment(t *testing.T) {
	dir := setup(t)
	var src, main strings.Builder
	src.WriteString("package main\n")
	main.WriteString("func main(){\n")
	for i := 1; i <= 12; i++ {
		var params, args, sum strings.Builder
		for j := range i {
			fmt.Fprintf(&params, ",a%d int", j)
			fmt.Fprintf(&args, ",a%d", j)
			fmt.Fprintf(&sum, "+a%d", j)
		}
		fmt.Fprintf(&src, `func probe%d(n,x int%s) int {
 if n<=%d{return x}
 return probe%d(n-1,x%s%s)+probe%d(n-1,x%s)
}
`, i, params.String(), i, i, sum.String(), args.String(), i, args.String())
		fmt.Fprintf(&main, "if probe%d(%d,1%s)!=%d{return}\n", i, i+1, strings.Repeat(",1", i), 2+i)
	}
	src.WriteString(main.String())
	src.WriteString("println(\"ok\")}")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

func TestSignedRecursionEntry(t *testing.T) {
	const direct = `func walk(n int)int{if n==0{return 0};return 1+walk(n-1)}`
	const pair = `func a(n int)int{if n==0{return 0};return b(1,n-1)}
func b(x,n int)int{if n<=0{return x};return x+a(n-1)}`
	for _, tc := range []struct {
		name, decl, body string
		ok               bool
	}{
		{"difference", "func f(x int)int{if x==0{return 0};return x-f(x-1)}", `if f(3)==2{println("ok")}`, true},
		{"panic", "func fail(i int){if i==0{panic(1)};fail(i-1)}", `defer func(){if recover()!=nil {println("ok")}}();fail(1)`, true},
		{"original mutual", "func a(n int)int{if n==0{return 0};return b(n-1)+1};func b(n int)int{if n<=0{return 0};return a(n-1)+1}", `if a(4)==4{println("ok")}`, true},
		{"literal", direct, "if walk(32)==32&&walk(0)==0{println(\"ok\")}", true},
		{"two entries", pair, "if a(4)==2&&b(1,-1)==1{println(\"ok\")}", true},
		{"copied entry", direct, `x:=10;y:=x;z:=y;if walk(z)==10{println("ok")}`, true},
		{"copied length", direct + "\nfunc start(s string)int{x:=len(s);n:=x;return walk(n)}", `if start("abc")==3{println("ok")}`, true},
		{"negative copy", direct, "n:= -1;x:=n;y:=x;_=walk(y)", false},
		{"mutated copy", direct, "n:=1;x:=n;x= -1;y:=x;_=walk(y)", false},
		{"sign change", direct + "\nfunc start(i uint)int{x:=int(i);n:=x;return walk(n)}", "_=start(^uint(0))", false},
		{"immutable", direct, `i:=2;if walk(i)==2{println("ok")}`, true},
		{"length", direct + "\nfunc start(x string)int{return walk(len(x))}", `if start("abc")==3{println("ok")}`, true},
		{"capacity", direct + "\nfunc start(x []int)int{return walk(cap(x))}", `a:=make([]int,3,5);if start(a)==5{println("ok")}`, true},
		{"mask", direct + "\nfunc start(i int)int{return walk(i&7)}", `if start(-5)==3{println("ok")}`, true},
		{"widen", direct + "\nfunc start(i uint8)int{return walk(int(i))}", `if start(255)==255{println("ok")}`, true},
		{"narrow", "func f(n int8)int8{if n==0{return 0};return n+f(n-1)};func start(x []int)int8{return f(int8(len(x)))}", "s:=make([]int,128);_=start(s)", false},
		{"reinterpret", direct + "\nfunc start(i uint)int{return walk(int(i))}", "_=start(^uint(0))", false},
		{"sign bit", direct + "\nfunc start(i int)int{return walk(i& -2)}", "_=start(-1)", false},
		{"mutate", direct, "n:=1;n--;n--;_=walk(n)", false},
		{"write through pointer", direct, "n:=1;p:=&n;*p= -1;_=walk(n)", false},
		{"negative local", direct, "n:= -1;_=walk(n)", false},
		{"negative", direct, "_=walk(-1)", false},
		{"second negative", direct, "_=walk(2);_=walk(-1)", false},
		{"mutual negative", pair, "_=b(1,2);_=a(-1)", false},
		{"unknown", direct + "\nfunc start(x int)int{return walk(x)}", "_=start(2)", false},
		{"underflow", "func walk(n int)int{if n==0{return 0};return walk(n-2)}", "_=walk(1)", false},
		{"exported", "func Walk(n int)int{if n==0{return 0};return Walk(n-1)}", "_=Walk(1)", false},
		{"reassign", "func walk(n int)int{if n==0{return 0};n=-1;return walk(n-1)}", "_=walk(1)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			if tc.ok {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfilesWith(t, dir, "unbounded call chain")
			}
		})
	}
}

func TestRecursiveBorrow(t *testing.T) {
	for _, tc := range []struct{ name, code, check string }{
		{"suffix", `func sum(p []byte)int{if len(p)==0{return 0};return int(p[0])+sum(p[1:])}`, `sum([]byte("AB"))==131`},
		{"prefix", `func size(s string)int{if len(s)==0{return 0};return 1+size(s[:len(s)-1])}`, `size("abcdef")==6`},
		{"halves", `func sum(p []byte)int{
			if len(p)<=1{if len(p)==0{return 0};return int(p[0])}
			mid:=len(p)/2
			return sum(p[:mid])+sum(p[mid:])
		}`, `sum([]byte{1,2,3,4,5})==15`},
		{"integer relay", `func a(n int)int{if n<=0{return 0};return b(n-1)+1}
			func b(n int)int{if n<=0{return 0};return a(n)+1}`, `a(4)==7`},
		{"suffix relay", `func walk(p []byte)int{if len(p)==0{return 0};return step(1,p)}
			func step(k int,p []byte)int{if len(p)==0{return 0};q:=p[1:];return k+walk(q)}`, `walk([]byte("abcd"))==4`},
		{"nested", `func parse(p []byte)int{
			if len(p)==0{return 0}
			if p[0]=='x'{return 1}
			if p[0]!='('{return 0}
			q:=p[1:]
			size:=parse(q)
			if size<1||len(q)<=size||q[size]!=')'{return 0}
			return size+2
		}`, `parse([]byte("(((x)))"))==7`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code+"\nfunc main(){if "+tc.check+`{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRejectRecursiveBorrow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unchanged", `return walk(p[:])`},
		{"full", `return walk(p[:len(p):len(p)])`},
		{"zero", `return walk(p[0:])`},
		{"rounding", `return walk(p[len(p)/2:])`},
		{"capacity", `return walk(p[1:cap(p)])`},
		{"regrowth", `q:=p[1:];return walk(q[:len(p)])`},
		{"replaced", `q:=p[1:];if p[0]==0{q=p};return walk(q)`},
		{"narrowed", `i:=uint8(len(p));return walk(p[i:])`},
		{"second path", `if p[0]==1{return walk(p)};return walk(p[1:])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func walk(p []byte)int{if len(p)==0{return 0};`+tc.body+`}
func main(){p:=make([]byte,4,12);println(walk(p))}`)
			// Capacity expansion, a narrowed endpoint or a mutable
			// loan may also fail the independent bounds or alias check.
			rejectProfiles(t, dir)
		})
	}
}

func TestRecursiveCapacity(t *testing.T) {
	// A second call around the cycle can examine the header, even
	// when the first use of the parameter only forwards it.
	for _, observation := range []string{"cap(q)", "inspect(q)"} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
func inspect(p []byte)int{return cap(p)}
func first(p []byte)int{if len(p)==0{return 0};return second(p)}
func second(p []byte)int{
	if len(p)==0{return 0}
	q:=p[1:]
	n:=first(q)
	return n+`+observation+`
}
func main(){p:=[]byte("abcd");println(first(p),second(p))}`)
		rejectProfilesWith(t, dir, "cannot observe a capacity")
	}
}

func TestRecursiveBorrowStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func sum(p []byte)int{
	if len(p)==0{return 0}
	n:=sum(p[1:])
	return n+int(p[0])
}
func worker(c chan int){
	p:=make([]byte,1<<17)
	p[0]=17
	p[len(p)-1]=25
	c<-sum(p)
}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		_, err := readLedger(r, "ok\n", func(generation, uint64) {})
		return err
	})
}

// Use the stock library as an oracle outside the checked program.
// Exercise early exits after ReadAll has grown and while unwinding
// deeply nested arrays and objects.
func TestJSONCheck(t *testing.T) {
	deep := strings.Repeat(`{"x":[`, 5000) + "0" + strings.Repeat("]}", 5000)
	cases := []string{
		"", "   \n", "null", "nullfalse", "true", "false", "tru", "NaN", "01", "-0", "-", "0.", "+2", "1E-", "2e+3", "-1.2e-3",
		`""`, `"\u0000\uD800"`, `"\u00gg"`, `"\n\t\/\\\""`, `"\x00"`, "\"\xff\"", "\"\x00\"",
		`[]`, `{}`, `[1,]`, `[1 2]`, `[,] `, `{"k":}`, `{"k" : 0,}`, `{1:2}`, `{"a":1,"a":false}`,
		" \r\n" + `{"records": [true, false, null, {"": 1.0e9}], "a":{}}` + "\t",
		"[" + strings.Repeat("0,", 65536) + "2]", deep, "[" + deep + "]", deep[:len(deep)-1],
		strings.Repeat("[", 10000) + strings.Repeat("]", 10000),
		strings.Repeat("[", 10001) + strings.Repeat("]", 10001),
		"[" + strings.Repeat(" ", 8192) + "0.1234E-56]", "1e+3.0", "00", "-.1", "1.e4",
		`{"a":[1,]}`, `{"a":[1}}`, `{"":true,"b":null]`, `"\\u"`, `"\u123"`, `"\u12g4"`,
		"\ufeff{}", "\v[]", "[]\x00",
	}
	// Exercise each byte position after a word of ordinary text.
	// The scalar scan must restart before the first special byte.
	for i := range 8 {
		prefix := `"` + strings.Repeat("a", 8+i)
		for _, suffix := range []string{`"`, `\u1234"`, `\"abc"`, `\q"`, "\x1faaaaaaa\"", "\xffaaaaaaa\"", `"extra"`} {
			cases = append(cases, prefix+suffix)
		}
	}
	for _, program := range []string{"jsoncheck", "jsonvalid"} {
		t.Run(program, func(t *testing.T) {
			checkJSON(t, streamProgram(t, program), nil, cases, func(input string) string {
				if json.Valid([]byte(input)) {
					return "valid\n"
				}
				return "invalid\n"
			})
		})
	}
}

// Check a worker reading framed JSON. The host splits the input
// independently, including empty lines and a final unterminated record.
func TestJSONLines(t *testing.T) {
	dir := streamProgram(t, "jsonlines")
	deep := strings.Repeat("[", 1024) + "0" + strings.Repeat("]", 1024)
	// Complete, shallow records fit in the worker's stack buffers.
	stack := []string{"", "\n", "\n\n", "[]\n", "true\nnull\n"}
	cases := []string{"false", "{}\r\n[1,]\ntrue",
		strings.Repeat("\n\"π\"\n{\"a\":1}\nnot json\n", 2048) + deep,
		strings.Repeat(deep+"\n"+deep[:len(deep)-1]+"\n", 32),
		strings.Repeat(" ", 65536) + "true\nfalse\n" + strings.Repeat("[", 32768),
		strings.Repeat(" ", 8191) + "1\r\n\nnull\n",
	}
	for _, n := range []int{8191, 8192, 8193} {
		cases = append(cases, strings.Repeat(" ", n-1)+"0\n"+strings.Repeat(" ", n)+"!")
	}
	checkJSON(t, dir, stack, cases, func(input string) string {
		valid, invalid := 0, 0
		for line := range strings.Lines(input) {
			if json.Valid([]byte(line)) {
				valid++
			} else {
				invalid++
			}
		}
		return fmt.Sprintf("%d %d\n", valid, invalid)
	})
}

func checkJSON(t *testing.T, dir string, stack, cases []string, oracle func(string) string) {
	t.Helper()
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for i, input := range append(stack, cases...) {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(input)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("case %d: %v", i, err)
			}
			want := oracle(input)
			if i < len(stack) {
				if string(out) != want {
					t.Fatalf("case %d: want %q with no heap events, got %q", i, want, out)
				}
				continue
			}
			stats, err := readLedger(bytes.NewReader(out), want, func(generation, uint64) {})
			if err != nil || stats.acquired == 0 {
				t.Fatalf("case %d, want %q: %+v, %v", i, want, stats, err)
			}
		}
	}
}

// Every activation owns a page before it chooses an edge. The panic at
// zero must unwind both step sizes through the forwarding function.
func TestGuardedFrameUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func walk(n int)int{
	p:=leaf.New(n)
	defer check(p,n)
	if n>=3{return step(n-3)+p[0]}
	if n>0{return step(n-1)+p[0]}
	panic(p[0])
}
func step(n int)int{return walk(n)}
func main(){
	x:=42
	defer func(){if recover()!=nil&&x==42{println("pass")}}()
	x=walk(7)
}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		const page = 2048 * 8
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", ownershipabi.MaxStackGrowth+ownershipabi.MinStackGrowth, page, page, page, page)
	}
}

func TestGuardedFrameWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func walk(p *int,n int)int{
	var frame [128]int
	frame[37]=n
	if n>0{
		v:=walk(&frame[37],n-1)
		return v+*p+frame[37]
	}
	return *p
}
func worker(c chan int){x:=0;c<-walk(&x,1600)}
func main(){c:=make(chan int);go worker(c);if <-c==2561600{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

// A failed open returns no buffer. A failed read can return an owned
// buffer. Neither may leave state behind for the next command argument.
func TestJSONFiles(t *testing.T) {
	dir := streamProgram(t, "jsonvalid")
	write(t, dir, "good", strings.Repeat(" ", 65536)+`{"ok":true}`)
	write(t, dir, "bad", "[1,]")
	cases := []struct{ path, want string }{
		{"missing", "not found"},
		{".", "is a directory"},
		{"good", "valid"},
		{"good/child", "read failed"},
		{"bad", "invalid"},
	}
	var args []string
	var want strings.Builder
	for range 8 {
		for _, tc := range cases {
			args = append(args, tc.path)
			fmt.Fprintln(&want, tc.path, tc.want)
		}
	}
	run := func(args ...string) []byte {
		t.Helper()
		cmd := testenv.Command(t, filepath.Join(dir, "app"), args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		if out := run(args...); string(out) != want.String() {
			t.Fatalf("%v: %q", flags, out)
		}
		if len(flags) == 0 {
			continue
		}
		if out, err := build(t, dir, append(flags, overlay)...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range cases {
			stats, err := readLedger(bytes.NewReader(run(tc.path)), tc.path+" "+tc.want+"\n", func(generation, uint64) {})
			if err != nil || stats.acquired != stats.released {
				t.Fatalf("%v %q: %+v %v", flags, tc.path, stats, err)
			}
		}
	}
}

// The report is streamed to stdout, independently of the lifetime
// events on stderr. An invalid record changes the final status without
// interrupting subsequent records.
func TestJSONReport(t *testing.T) {
	dir := streamProgram(t, "jsonreport")
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		var baseline ledgerStats
		for _, input := range []string{"", "true\nnull", strings.Repeat(" ", 8193) + "[]\n\n{}", "[1,]\n{}\r\n0", strings.Repeat("{\"x\":1}\n", 128), strings.Repeat("{\"x\":1}\n", 4096)} {
			var log, want bytes.Buffer
			status, line := 0, 0
			for text := range strings.Lines(input) {
				line++
				valid := json.Valid([]byte(text))
				if !valid {
					status = 1
				}
				fmt.Fprintf(&want, "{\"line\":%d,\"valid\":%t}\n", line, valid)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(input)
			cmd.Stderr = &log
			out, err := cmd.Output()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status || !bytes.Equal(out, want.Bytes()) {
				t.Fatalf("%v: %d lines: want exit %d and %d bytes, got %v and %d bytes", flags, line, status, want.Len(), err, len(out))
			}
			if len(flags) == 0 {
				if log.Len() != 0 {
					t.Fatalf("diagnostic: %s", log.String())
				}
				continue
			}
			// Empty input can return without ever allocating a record.
			// The ledger requires at least one allocation event.
			if line == 0 && log.Len() == 0 {
				continue
			}
			// For this command the observed exit status is the completion
			// event. No worker or process-scoped table remains live at exit.
			completion := fmt.Sprintf("exit %d\n", cmd.ProcessState.ExitCode())
			stats, err := readLedger(io.MultiReader(&log, strings.NewReader(completion)), completion, func(generation, uint64) {})
			if err != nil || stats.acquired != stats.released {
				t.Fatalf("%v: %d lines: %+v %v", flags, line, stats, err)
			}
			if line == 128 {
				baseline = stats
			}
			if line == 4096 {
				if stats.acquired <= baseline.acquired || stats.peakBytes > baseline.peakBytes*2 || stats.peakObjects > baseline.peakObjects*2 {
					t.Fatalf("unbounded live state: %+v -> %+v", baseline, stats)
				}
				t.Logf("%v: 128 lines %+v, 4096 lines %+v", flags, baseline, stats)
			}
		}
	}
}
