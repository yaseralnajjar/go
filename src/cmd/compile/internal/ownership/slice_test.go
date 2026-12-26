// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Compare every capacity transition against ordinary Go, from the compiler's
// small stack buffer through size classes and multi-page mappings.
func TestOwnedAppend(t *testing.T) {
	dir := setup(t)
	for _, elem := range []string{"byte", "int16", "uint32", "uintptr", "bool"} {
		t.Run(elem, func(t *testing.T) {
			value, check := "element(i)", "v != element(i)"
			if elem == "bool" {
				value, check = "i%2 == 0", "v != (i%2 == 0)"
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
type element %s
func bits(n int) {
	for i := uint(0); i < 24; i++ {
		if n & (1 << i) == 0 { print("0") } else { print("1") }
	}
	println("")
}
func main() {
	var s []element
	if s != nil { println("bad"); return }
	empty := make([]element, 0)
	if empty == nil { println("bad"); return }
	for i := 0; i < 80000; i++ {
		old := cap(s)
		s = append(s, %s)
		if cap(s) != old { bits(cap(s)) }
	}
	for i, v := range s { if %s { println("bad"); return } }
	println("ok")
}`, elem, value, check))
			out := compareAppendOutput(t, dir)
			if !strings.HasSuffix(out, "ok\n") || strings.Count(out, "\n") < 5 {
				t.Fatalf("unexpected capacity trace:\n%s", out)
			}
		})
	}
}

func TestOwnedAppendOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func change(s []int) int { if len(s) > 0 { s[0] = 7 }; return 3 }
func check(v []int) { if len(v) == 3 && v[0] == 7 && v[2] == 3 { println("ok") } }
func main() {
	s := make([]int, 1, 1)
	s[0] = 5
	s = append(s, s[0], change(s))
	defer check(s)
	if len(s) == 3 && s[1] == 7 { println("after") } else { println("before") }
}`)
	// The order pass evaluates the function call before loading s[0].
	compareOutputs(t, dir, "after\nok\n")
}

func TestOwnedAppendLabeledExit(t *testing.T) {
	const body = `
 n:=0
Loop:
 for range 4 {
  var s []int
  for i:=range 8193{s=append(s,i)}
  if len(s)!=8193||s[8192]!=8192{break Loop}
  n++
  if n<3{continue Loop}
  break Loop
 }
`
	for _, src := range []string{
		"func main(){" + body + `;if n==3{println("ok")}}`,
		"func w(c chan<- int){" + body + `;c<-n}
func main(){c:=make(chan int);go w(c);n:=<-c;if n==3{println("ok")}}`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", "package main\n"+src)
		checkProfiles(t, dir, "ok\n")
	}
}

func TestOwnedAppendRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, want string }{
		{"element_alias", "s:=make([]int,1); p:=&s[0]; s=append(s,2); use(p)", "access to s conflicts with live borrow p declared at"},
		{"tuple", "s:=make([]int,1); s[0],s=1,append(s,2)", "unsupported statement"},
		{"nested", "var s []int; s=append(append(s,1),2)", "local owner"},
		{"conditional_defer", "if true { var s []int; if len(s)==0 { defer read(s) }; s=append(s,1) }", "outlive"},
		{"block_defer", "if true { var s []int; s=append(s,1); defer read(s) }", "outlive"},
		{"goto", "L: for { var s []int; s=append(s,1); if len(s)==0 { goto L }; break }", "unsupported"},
		{"goto", "L: var s []int; s=append(s,1); if len(s)>1 {goto L}", "unsupported"},
		{"oversize_make", "s:=make([]byte,1<<49); s=append(s,1); if len(s)>0 {print(\"ok\")}", "ownership:"},
		{"range", "var s []int; for range s { s=append(s,1) }", "borrowed by range"},
		{"subrange", "var s []int; for range s[:] { for range 2 { s=append(s,1) } }", "borrowed by range"},
		{"defer", "var s []int; defer read(s); for range s { s=append(s,1) }", "borrowed by range"},
		{"defer_element", "if true { s:=make([]int,1); if len(s)>0 { defer use(&s[0]) }; s=append(s,1) }", "outlive"},
		{"capture", "var s []int; func(){ s=append(s,1) }()", "local owner"},
		{"borrow", "func(s []int){ s=append(s,1) }(make([]int,0))", "ownership:"},
		{"spread_deferred", "var s []int; defer read(s); for range s { s=append(s,s...) }", "borrowed by range"},
		{"spread_view", "var s []int; s=append(s,s[:1]...)", "ownership:"},
		{"lower_capacity", "s:=make([]byte,8); s=s[:4:4]; s=append(s,1)", "fresh"},
		{"repeated alias", "var s []int; s=append(s,1); for range 2{t:=s; s=append(s,1); read(t)}", "slice capacity depends on inlining"},
		{"inline alias", "var s []int; s=append(s,1); t:=s; s=append(s,1); read(t)", "slice capacity depends on inlining"},
		{"reset with live view", "var s []int; s=append(s,1); v:=s[:]; s=nil; read(v)", "ownership:"},
		{"shift base", "var s []int; s=append(s,1); s=s[1:]", "fresh"},
		{"other", "var a,b []int; b=append(a,1); read(b)", "local owner"},
		{"overlarge_element", "var s [][129]byte; var a [129]byte; s=append(s,a)", "scalar elements"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, body := range []string{"func main(){" + tc.code + "}", "func w(c chan int){" + tc.code + "};func main(){c:=make(chan int);go w(c)}"} {
				write(t, dir, "main.go", "package main\nfunc read([]int){}\nfunc use(*int){}\n"+body)
				if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected %q: %v\n%s", tc.want, err, out)
				}
			}
		})
	}
}

func TestOwnedAppendCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(n int) int {
	total := 0
	for i := range 8 {
		s := make([]int, 0, 3)
		for j := range n { s = append(s, j) }
		// Integer range holds a count and permits growth of s.
		for range len(s) { s = append(s, 0); break }
		for _, x := range s { total += x }
		if i == 0 { continue }
		if i == 1 && n%2 == 0 { break }
		if i == 2 { return total }
	}
	return total
}
func main() {
	sum := 0
	for i := range 1024 { sum += run(2048+i%2) }
	if sum == 512*(2*2048*2047/2 + 3*2049*2048/2) { println("ok") }
}`)
	compareOutputs(t, dir, "ok\n")
	// Each exit path would leak more than 32 MiB across the run if
	// replaced and final mappings were left for process exit.
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}

// Consume the result through a checked borrow. Reslicing up to cap exposes
// the zeroed tail of reused cells, pool pages and kernel mappings.
func TestOwnedAppendZeroTail(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func fill(s []byte) { for i := range s { s[i] = 0xdd } }
//go:noinline
func tail(s []byte, start int) bool {
	for i, v := range s { if i >= start && v != 0 { return false } }
	return true
}
//go:noinline
func run(n int) int {
	var s []byte
	for i := range n {
		s = append(s, byte(i))
		if !tail(s[:cap(s)], len(s)) { return -1 }
	}
	fill(s[:cap(s)])
	if len(s) > 0 { return int(s[len(s)-1]) }
	return 0
}
func main() {
	for range 3 {
		if run(17) != 221 || run(8193) != 221 { return }
	}
	println("ok")
}`)
	compareOutputs(t, dir, "ok\n")
}

func TestOwnedAppendInitialCapacity(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
func emit(x uint64) {
	for i := uint(0); i < 64; i++ {
		if x & (1<<i) == 0 { print("0") } else { print("1") }
	}
	println("")
}
`)
	var main strings.Builder
	for _, capacity := range []int{0, 1, 31, 32, 33, 255, 256, 257} {
		lengths := []int{0}
		if capacity > 0 {
			lengths = append(lengths, capacity)
		}
		for _, length := range lengths {
			name := fmt.Sprintf("cap%dlen%d", capacity, length)
			fmt.Fprintf(&src, `//go:noinline
func %s() {
	s := make([]byte, %d, %d)
	var h uint64
	for i := range 8192 {
		if i%%3 == 0 { s = append(s, byte(i), byte(i+1), byte(i+2)) } else { s = append(s, byte(i)) }
		h = (h ^ uint64(cap(s))) * 16777619 + uint64(len(s))
	}
	for _, b := range s { h = h*31 + uint64(b) }
	emit(h)
}
`, name, length, capacity)
			fmt.Fprintf(&main, "%s()\n", name)
		}
	}
	write(t, dir, "main.go", src.String()+"func main(){\n"+main.String()+"}\n")
	if out := compareAppendOutput(t, dir); strings.Count(out, "\n") != 15 {
		t.Fatalf("unexpected trace:\n%s", out)
	}
}

func compareAppendOutput(t *testing.T, dir string, flags ...string) string {
	t.Helper()
	run := func(flags ...string) string {
		t.Helper()
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v\n%s", flags, err, out)
		}
		return string(out)
	}
	want := run(flags...)
	if got := run(append([]string{"-ownership"}, flags...)...); got != want {
		t.Fatalf("ordinary:\n%sownership:\n%s", want, got)
	}
	return want
}

func TestOwnedAppendFromSelf(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main() {
	s := make([]int, 2)
	s[0] = 13
	s[1] = 17
	for range 10000 {
		if len(s) >= 2 { s = append(s, s[0], s[len(s)-1]) }
	}
	for i, x := range s {
		if i%2 == 0 && x != 13 || i%2 == 1 && x != 17 { return }
	}
	if len(s) == 20002 { println("ok") }
}`)
	compareOutputs(t, dir, "ok\n")
}

func TestOwnedAppendBufferReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func tail(s []byte) bool {
	for _,v:=range s[len(s):cap(s)] {if v!=0 {return false}}
	return true
}
//go:noinline
func check(n int) bool {
	for round:=range 4 {
		var s []byte
		for i:=range n+round {
			s=append(s,byte(i+1),0xee,0xff)
			if !tail(s) {return false}
		}
		for i,v:=range s {
			if i%3==0 && v!=byte(i/3+1) {return false}
		}
	}
	return true
}
func main(){if check(7) && check(20) && check(2000) {println("pass")}}`)
	compareOutputs(t, dir, "pass\n")
}

// An ordinary inlined invocation may already have consumed its caller's
// stack buffer. Repeated calls reveal that through cap even with no borrows.
func TestOwnedAppendRepeatedInline(t *testing.T) {
	for _, pragma := range []string{"", "//go:noinline\n"} {
		dir := setup(t)
		write(t, dir, "main.go", "package main\n"+pragma+`func capacity(n int)int{
			var s []byte
			h:=0
			for i:=range n{s=append(s,byte(i));h=h*31+cap(s)}
			for range s{h++}
			for _,v:=range s{h+=int(v)}
			return h
		}
		func main(){total:=0;for i:=range 8{total+=capacity(i)};for i:=range 24{if total&(1<<uint(i))!=0{print("1")}else{print("0")}};println("")}`)
		for _, flags := range [][]string{nil, {"-gcflags=all=-l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("ordinary %v: %v %s", flags, err, out)
			}
			app := filepath.Join(dir, "app")
			want, err := testenv.Command(t, app).CombinedOutput()
			if err != nil || len(want) != 25 {
				t.Fatalf("ordinary %v: %v %q", flags, err, want)
			}
			out, err := build(t, dir, append([]string{"-ownership"}, flags...)...)
			if pragma == "" && len(flags) == 0 {
				if err == nil || !strings.Contains(out, "inlined into a loop") {
					t.Fatalf("missing capacity diagnostic: %v %s", err, out)
				}
				continue
			}
			if err != nil {
				t.Fatalf("checked %v: %v %s", flags, err, out)
			}
			if got, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(got) != string(want) {
				t.Fatalf("checked %v: %v %q, want %q", flags, err, got, want)
			}
		}
	}
}

// The ordinary compiler trims a small frame allocation to a size class
// when saving the header for defer. A heap-backed slice keeps its capacity.
func TestOwnedAppendDeferredCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func show(s []int) {
	switchCap(cap(s))
}
func switchCap(n int) {
	if n==2 {print("2")} else if n==3 {print("3")} else if n==4 {print("4")} else if n==8 {print("8")} else {print("?")}
}
//go:noinline
func two(){ var s []int; s=append(s,1); s=append(s,2); defer show(s) }
//go:noinline
func three(){ var s []int; s=append(s,1); s=append(s,2); s=append(s,3); defer show(s) }
//go:noinline
func direct(){ var s []int; s=append(s,1); s=append(s,2); s=append(s,3); switchCap(cap(s)); defer show(s) }
//go:noinline
func heap(){ var s []int; for i:=range 7 {s=append(s,i)}; defer show(s) }
func main(){two();three();direct();heap();println("")}
`)
	for _, tc := range []struct{ flags, want string }{
		{"", "23338\n"}, {"-l", "23338\n"}, {"-N -l", "24448\n"},
	} {
		var flags []string
		if tc.flags != "" {
			flags = []string{"-gcflags=all=" + tc.flags}
		}
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != tc.want {
				t.Fatalf("%v %v: %v %q, want %q", mode, flags, err, got, tc.want)
			}
		}
	}
}

func TestOwnedAppendExplicitMainCall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func again(){main()}
func main(){var s []int;s=append(s,1);if cap(s)>0{println("ok")}}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "inlined into a loop") {
		t.Fatalf("explicit caller: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-l"); err != nil {
		t.Fatalf("noinline: %v %s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("noinline executable: %v %q", err, out)
	}
}

// Each owner has its own backing store even though their element types
// match. The third owner uses the one-shot buffer rather than the ladder.
func TestOwnedAppendDistinctBuffers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func f(n int) int {
	var a,b,d []uint64
	for i:=range n {
		a=append(a,uint64(i+1))
		b=append(b,uint64(i+11))
		d=append(d,uint64(i+21))
	}
	for i,v:=range a {if v!=uint64(i+1){return 0}}
	for i,v:=range b {if v!=uint64(i+11){return 0}}
	for range d{}
	for i,v:=range d {if v!=uint64(i+21){return 0}}
	return cap(a)*100+cap(b)*10+cap(d)
}
func main(){
	v:=f(3)
	if v==334 {println("334")}else if v==444 {println("444")}else{println("bad")}
}`)
	for _, tc := range []struct{ flag, want string }{{"", "334\n"}, {"all=-l", "334\n"}, {"all=-N -l", "444\n"}} {
		for _, checked := range []bool{false, true} {
			var flags []string
			if checked {
				flags = append(flags, "-ownership")
			}
			if tc.flag != "" {
				flags = append(flags, "-gcflags="+tc.flag)
			}
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build %v: %v %s", flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("run %v: %v %q, want %q", flags, err, out, tc.want)
			}
		}
	}
}

func TestSliceViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Fill(a,b []int){if len(a)>0{a[0]=5};if len(b)>0{b[0]=7}}
func Set(s []int){if len(s)>=2{a:=s[:1:1];b:=s[1:2:2];Fill(a,b)}}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	s:=make([]int,1,2)
	s[0]=5
	a:=s[:2]
	s=append(s,42)
	if a[1]!=42{return}
	s=append(s,1)
	s[0]=1
	if a[0]!=5||a[1]!=42||len(s)!=3{return}
	b:=s
	leaf.Set(b)
	if s[0]+s[1]!=12{return}
	s=append(s,b[0])
	if s[3]!=5{return}
	var z []int
	old:=z
	z=append(z,1)
	if old!=nil||cap(old)!=0{return}
	t:=make([]int,2)
	leaf.Set(t)
	x:=t[1:]
	total:=0
	for _,v:=range x { total+=v }
	if total==7{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSliceViewConflicts(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"spread borrow", "s=append(s,1);t:=s;s=append(s,t...);read(t)"},
		{"spread backedge", "s=append(s,1);t:=s;for range 2{s=append(s,t...)}"},
		{"backedge", "for i:=range 2 { t:=s; s=append(s,i); read(t) }"},
		{"join", "if yes{s=append(s,1)};t:=s[:];s=append(s,2);read(t)"},
		{"loop live", "s=append(s,1); t:=s; for i:=range 2 {read(t);s=append(s,i)}"},
		{"shared capacity", "a:=make([]int,2);b:=a[:1];c:=a[1:];write(b,c)"},
		{"through root", "a:=make([]int,2);b:=a[1:];write(a,b)"},
		{"view append", "t:=s;t=append(t,2);read(t)"},
		{"defer", "s=append(s,1);t:=s;defer read(t);s=append(s,2)"},
		{"range", "s=append(s,1);t:=s;for range t {s=append(s,2)}"},
		{"capture", "s=append(s,1);t:=s;f:=func(){read(t)};s=append(s,2);f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func write(a,b []int){a[0]=b[0]}
func read(a []int){}
func test(yes bool){var s []int;read(s);`+tc.body+`}
func main(){test(true)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want checked rejection: %v\n%s", err, out)
			}
		})
	}
}

// Exercise every pointer-free scalar width and compare the capacity
// history, including self growth across size classes and mapped pages.
func TestSpreadAppend(t *testing.T) {
	for _, elem := range []string{"byte", "int16", "uint32", "uintptr", "bool"} {
		t.Run(elem, func(t *testing.T) {
			dir := setup(t)
			v := "element(i)"
			if elem == "bool" {
				v = "i%2==0"
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
type element %s
func main(){
	var s, empty []element
	s=append(s,s...)
	if s!=nil{return}
	var seed [16]element
	for i:=range seed{seed[i]=%s}
	var h uint64
	for i:=range 6000{
		s=append(s,seed[:]...)
		if i==30||i==2000{s=append(s,s...)}
		s=append(s,empty...)
		h=h*16777619+uint64(cap(s))
	}
	for i,v:=range s{if v!=seed[i&15]{return}}
	for i:=range uint(64){
		if h&(1<<i)==0 {print("0")}else{print("1")}
	}
	println("ok")
}`, elem, v))
			if out := compareAppendOutput(t, dir); len(out) != 67 || !strings.HasSuffix(out, "ok\n") {
				t.Fatalf("invalid trace %q", out)
			}
		})
	}
}

func TestSpreadSources(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type bytes []byte
func named()bool{
	var s bytes
	s=append(s,[]byte(nil)...)
	if s!=nil{return false}
	s=append(s,"abcd"...)
	if s[3]!='d'{return false}
	v:=s[1:3]
	s=append(s,v...)
	return s[4]=='b'&&s[5]=='c'
}
func buf()[]byte{return make([]byte,2,8193)}
func self()bool{
	s:=buf()
	copy(s[8192:8193],"K")
	s=append(s,s[1:8193]...)
	return len(s)==8194&&s[8193]=='K'
}
func worker(c chan int){
	var s []byte
	s=append(s,"ab"...)
	s=append(s,s...)
	c<-len(s)
}
func from(x string)bool{
	v:=x+x
	var s []byte
	s=append(s,v...)
	if len(v)>1{s=append(s,v[1:]...)}
	s=append(s,[]byte{7,9}...)
	return len(s)==9&&s[0]=='a'&&s[4]=='b'&&s[8]==9
}
func within()bool{
	s:=make([]int,8)
	for i:=range s{s[i]=i}
	s=s[:3]
	s=append(s,s[2:7]...)
	return len(s)==8&&s[3]==2&&s[7]==6
}
func main(){
	c:=make(chan int)
	go worker(c)
	if <-c==4&&from("ab")&&within()&&self()&&named(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Enumerate every source interval, including empty slices and tails
// beyond len. Compute the expected bytes before modifying the destination.
func TestSpreadIntervals(t *testing.T) {
	const data = "abcdef"
	var src, main strings.Builder
	src.WriteString("package main\n")
	main.WriteString("func main(){\n")
	for length := 0; length <= len(data); length++ {
		for lo := 0; lo <= len(data); lo++ {
			for hi := lo; hi <= len(data); hi++ {
				name := fmt.Sprintf("test%d_%d_%d", length, lo, hi)
				fmt.Fprintf(&src, `func %s()bool{
	s:=make([]byte,%d,%d)
	copy(s[:%d],%q)
	s=append(s,s[%d:%d]...)
	v:=string(s)
	return v==%q
}
`, name, length, len(data), len(data), data, lo, hi, data[:length]+data[lo:hi])
				fmt.Fprintf(&main, "if !%s(){println(%q);return}\n", name, name)
			}
		}
	}
	main.WriteString("println(\"pass\")\n}")
	dir := setup(t)
	write(t, dir, "main.go", src.String()+main.String())
	checkProfiles(t, dir, "pass\n")
}

// Exercise every interval of the original array after shortening. The
// source can extend beyond the new length, overlap the destination, or
// remain in a retired allocation until growth finishes copying.
func TestSpreadAfterTruncation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func test(n,lo,hi int)bool{
 s:=make([]uint64,12)
 for i:=range s{s[i]=uint64(1+i)}
 if 0<=n&&n<=12&&0<=lo&&lo<=hi&&hi<=12{
 s=s[:n]
 s=append(s,s[lo:hi]...)
 if len(s)!=n+hi-lo{return false}
 for i,v:=range s{
  want:=i+1
  if i>=n{want=lo+i-n+1}
  if v!=uint64(want){return false}
 }
 return true
 }
 return false
}
func main(){
 for n:=range 13 { for lo:=range 13 { for hi:=range 13 {
  if lo<=hi&&!test(n,lo,hi){println("fail");return}
 }}}
 println("ok")
}
`)
	checkProfiles(t, dir, "ok\n")
}

func TestGuardedTruncationReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"capacity alone", "if 0<=n&&n<=8{s=s[:n]}"},
		{"negative", "if n<=4{s=s[:n]}"},
		{"mutated", "if 0<=n&&n<=4{n++;s=s[:n]}"},
		{"aliased", "p:=&n;if 0<=n&&n<=4{*p=5;s=s[:n]}"},
		{"narrowed", "if uint8(n)<=4{s=s[:n]}"},
		{"different arm", "if 0<=n&&n<=4{}else{s=s[:n]}"},
		{"shortened", "if 0<=n&&n<=4{s=s[:2];s=s[:n]}"},
		{"backedge", "if 0<=n&&n<=4{for range 2{s=s[:n];s=s[:0]}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc run(n int){s:=make([]int,4,8);"+tc.code+"}\nfunc main(){run(2)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice truncation requires") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

// The backing store needs its capacity for cleanup. That read is
// independent of a source-level observation of the same slice.
func TestAdoptionCapacity(t *testing.T) {
	for _, op := range []string{"len", "cap"} {
		t.Run(op, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func build(s string)string{
 b:=make([]byte,0,len(s))
 for i:=range len(s){b=append(b,s[i])}
 if `+op+`(b)<1{return "empty"}
 return string(b)
}
func main(){
 for range 2{println(build("x"))}
}`)
			if op == "len" {
				checkProfiles(t, dir, "x\nx\n")
				return
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice capacity may change") {
				t.Fatalf("expected capacity diagnostic: %v %s", err, out)
			}
		})
	}
}
