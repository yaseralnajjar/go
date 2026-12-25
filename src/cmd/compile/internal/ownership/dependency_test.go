// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

func TestDependencyReachability(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
var data = [8]struct{ v int }{3: {v:4}}
var unused = [2]*int{new(int)}
var seed = start()
func start() int { println("seed"); return 17 }
func init() { bump() }
func bump() { seed++ }
func Left() int {return helper()}
func helper() int {return seed}
func Right() int {return 24}
func Hidden() int {return bad()}
func bad() int { m:=make(map[float64]int); m[0]=1; return m[0] }
`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "mid/mid.go", `package mid
import . "example.org/check/leaf"
func Read() int {return Left()}`)
	const src = `package main
import alias "example.org/check/leaf"
import "example.org/check/mid"
func main(){if alias.Right()+mid.Read()==42{println("ok")}}`
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "seed\nok\n")

	// Reuse the same build cache. Changing an importer must change the
	// checked leaf even when the sources of the leaf have not changed.
	reject := func(args ...string) {
		t.Helper()
		if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "leaf/leaf.go:") ||
			!strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected checked rejection in leaf for %v: %v\n%s", args, err, out)
		}
	}
	write(t, dir, "main.go", strings.Replace(src, "Right()", "Hidden()", 1))
	reject("-ownership")
	write(t, dir, "main.go", src)
	reject("-ownership", "./leaf")
	write(t, dir, "main.go", `package main
import _ "example.org/check/leaf"
func main(){println("ok")}`)
	checkProfiles(t, dir, "seed\nok\n")
	for _, extra := range []string{
		"func init(){bad()}",
		"var z = Hidden()",
		"var x = [1]int{bad()}",
		"var table = [2]*int{new(bad())}",
	} {
		write(t, dir, "leaf/leaf.go", leaf+extra)
		reject("-ownership")
	}
}

func TestDependencyArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nfunc Kept()int{return 1};func Omitted()int{return 2}")
	write(t, dir, "roots", "ownershiproots Kept\n")
	write(t, dir, "imports", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	out := must(goTool, "tool", "nm", "leaf.a")
	if strings.Contains(out, "leaf.Omitted") || !strings.Contains(out, "leaf.Kept") {
		t.Fatalf("unexpected code in dependency archive:\n%s", out)
	}
	// Even a stale or incomplete request cannot authorize a scalar call
	// to an omitted function. The compiler must reject it before linking.
	write(t, dir, "main.go", "package main\nimport \"leaf\"\nfunc main(){_ = leaf.Omitted()}")
	out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "main", "-importcfg", "imports", "main.go")
	if err == nil || !strings.Contains(out, "missing ownership summary for Omitted") {
		t.Fatalf("omitted function: %v\n%s", err, out)
	}
}

func TestDependencyUnicode(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "unicode/utf16"
import "unicode/utf8"
func main(){
	if utf16.IsSurrogate(0xd800) && !utf8.ValidRune(0xd800) &&
		utf8.ValidRune(0x10ffff) && !utf8.ValidRune(-1) && !utf8.ValidRune(0x110000) &&
		utf16.DecodeRune(0xd800, 0xdc00)==0x10000 && utf16.DecodeRune(1, 2)==0xfffd {
		println("ok")
	}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDependencyGenericHelper(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
func Apply[T ~int](n T) int{return helper(int(n))}
func helper(n int) int {return step(n)+1}
func step(n int) int {return n+1}
func Unused() map[string]bool {return nil}`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Apply(40)==42{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "leaf/leaf.go", strings.Replace(leaf, "return step(n)+1", "return len(Unused())", 1))
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "leaf/leaf.go:") ||
		!strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("unverified helper in generic body: %v\n%s", err, out)
	}
}

func TestDependencyBits(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "math/bits"
//go:noinline
func count(x uint64) int{return bits.OnesCount64(x)}
func main(){
	if count(1<<63|3)==3 && count(0)==0 && count(^uint64(0))==64 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDependencyUnusedAlias(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	const prefix = `package leaf
import _ "unsafe"
//go:linkname local other.Value
var local int
`
	const read = `func Read() int{return local}
func Kept() int{return 42}
`
	write(t, dir, "leaf.go", prefix+read)
	write(t, dir, "roots", "ownershiproots Kept\n")
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go"}
	must(goTool, args...)
	out := must(goTool, "tool", "nm", "leaf.a")
	if strings.Contains(out, "other.Value") || strings.Contains(out, "leaf.local") || !strings.Contains(out, "leaf.Kept") {
		t.Fatalf("unexpected alias in archive:\n%s", out)
	}
	for _, tc := range []struct{ name, src, roots string }{
		{"read", prefix + read, "Kept Read"},
		{"write", prefix + "func Kept(){local=42}", "Kept"},
		{"closure", prefix + "func Kept(){func(){_=local}()}", "Kept"},
		{"initializer", prefix + read + "func init(){local++}", "Kept"},
		{"generic", prefix + read + "func Get[T any]()int{return local}", "Kept"},
		{"initialized", strings.Replace(prefix, "var local int", "var local int=17", 1) + read, "Kept"},
		{"exported", strings.ReplaceAll(prefix+read, "local", "Exported"), "Kept"},
		{"live sibling", prefix + "//go:linkname other another.Value\nvar other int\n" + read, "Read"},
		{"named", strings.Replace(prefix, `_ "unsafe"`, `u "unsafe"`, 1) + read + "const size=u.Sizeof(0)", "Kept"},
		{"dot", strings.Replace(prefix, `_ "unsafe"`, `. "unsafe"`, 1) + read + "const size=Sizeof(0)", "Kept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "roots", "ownershiproots "+tc.roots+"\n")
			write(t, dir, "leaf.go", tc.src)
			out, err := run(goTool, args...)
			if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership diagnostic: %v\n%s", err, out)
			}
			switch tc.name {
			case "read", "live sibling":
				if !strings.Contains(out, "leaf.go:4:5: ownership: cannot verify package variable local linked to other.Value by //go:linkname") ||
					strings.Contains(out, "another.Value") || strings.Contains(out, "import of") {
					t.Fatalf("expected only the retained alias: %s", out)
				}
			case "named", "dot":
				if !strings.Contains(out, `ownership: import of "unsafe" is unsupported`) {
					t.Fatalf("missing unsafe import diagnostic: %s", out)
				}
			}
		})
	}
}

func TestDependencyColor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "image/color"
func check(y uint8)bool{
	r,g,b,a:=(color.Gray{Y:y}).RGBA()
	return r==uint32(y)*257 && g==r && b==r && a==65535
}
func main(){for i:=range 256 {if !check(uint8(i)){return}};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDependencyInitializers(t *testing.T) {
	dir := setup(t)
	const prefix = `package leaf
type I interface{ Run() int }
type box struct{ f func() int }
func(b *box)Run()int{return b.f()}
func callback()int{println("callback");return 1}
func wrap(f func()int)I{return &box{f}}
func record(n int)int{if n==1{println("one")}else{println("two")};return n}
var first=record(1)
`
	const suffix = `
var second=record(2)
func init(){println("init")}
func Answer()int{return first+second}
`
	const main = `package main
import "example.org/check/leaf"
func main(){if leaf.Answer()==3{println("pass")}}`
	write(t, dir, "main.go", main)
	write(t, dir, "leaf/leaf.go", prefix+"var X=wrap(callback)"+suffix)
	checkProfiles(t, dir, "one\ntwo\ninit\npass\n")
	reject := func() {
		t.Helper()
		if out, err := build(t, dir); err != nil {
			t.Fatalf("ordinary build: %v %s", err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected initializer rejection: %v %s", err, out)
		}
	}
	write(t, dir, "main.go", main+"\nfunc use(){_=leaf.X}")
	reject()
	write(t, dir, "main.go", main)
	for _, tc := range []struct{ name, decl string }{
		{"init reads", `var X=wrap(callback);func init(){_=X}`},
		{"init writes", `var X=wrap(callback);func init(){X=nil}`},
		{"generic", `var X=wrap(callback);func get[T any]()I{return X}`},
		{"effect", `func trace()I{println("trace");return wrap(callback)};var X=trace()`},
		{"argument", `func arg()func()int{println("trace");return callback};var X=wrap(arg())`},
		{"index", `var X=wrap([1]func()int{callback}[first])`},
		{"panic", `func fail()I{panic(1)};var X=fail()`},
		{"assertion", `var X=any(1).(I)`},
		{"deref", `var q *I;var X=*q`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "leaf/leaf.go", prefix+tc.decl+suffix)
			reject()
		})
	}
}

// An unused importer can instantiate a body that is outside the
// checked language. Reachability of the generic copy must follow the
// consumer, even when the callee and the instantiation live in different
// packages. Reuse the cache when selecting each importing function.
func TestImportedInstanceRoots(t *testing.T) {
	dir := setup(t)
	write(t, dir, "gen/gen.go", `package gen
func Good[T ~int](n T) T {return n+1}
func Bad[T ~int](n T) T {m:=make(map[float64]T);m[0]=n;return m[0]}
func Nested[T ~int](n T) T {return Bad(n)}
`)
	const leaf = `package leaf
import "example.org/check/gen"
func Kept()int{return gen.Good(41)}
func Hidden()int{return gen.Bad(1)}
func Nested()int{return gen.Nested(1)}
func Stored()int{f:=gen.Bad[int];return f(1)}
func Closure()int{return func()int{return gen.Bad(1)}()}
`
	write(t, dir, "leaf/leaf.go", leaf)
	selectRoot := func(name string) {
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.`+name+`() == 42 { println("pass") }}`)
	}
	selectRoot("Kept")
	checkProfiles(t, dir, "pass\n")
	for _, name := range []string{"Hidden", "Nested", "Stored", "Closure"} {
		selectRoot(name)
		rejectProfiles(t, dir)
	}
	selectRoot("Kept")
	checkProfiles(t, dir, "pass\n")
	write(t, dir, "leaf/leaf.go", leaf+"func init(){ Hidden() }")
	rejectProfiles(t, dir)
}

// Vary only the importer. An omitted global must not survive in
// the archive or be mistaken for a checked definition on a cache hit.
func TestDependencyZeroRoots(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
var Hook func()int
func Read() int {return Hook()}
func Kept() int {return 42}`
	const main = `package main
import "example.org/check/leaf"
func main(){println(leaf.Kept())}`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")
	for _, call := range []string{"leaf.Hook()", "leaf.Read()"} {
		write(t, dir, "main.go", strings.Replace(main, "leaf.Kept()", call, 1))
		rejectProfilesWith(t, dir, "package variable Hook of type func() int")
	}
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "42\n")
	if out, err := build(t, dir, "-ownership", "./leaf"); err == nil || !strings.Contains(out, "package variable Hook of type func() int") {
		t.Fatalf("explicit package: %v %s", err, out)
	}
}

func TestDependencyZeroArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nvar Hook func()int;func Kept()int{return 41}")
	write(t, dir, "roots", "ownershiproots Kept\n")
	write(t, dir, "imports", "packagefile leaf=leaf.a\n")
	must(tool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-importcfg", "roots", "-o", "leaf.a", "leaf.go")
	if out := must(tool, "tool", "nm", "leaf.a"); strings.Contains(out, "leaf.Hook") || !strings.Contains(out, "leaf.Kept") {
		t.Fatalf("unexpected archive globals:\n%s", out)
	}
	write(t, dir, "main.go", `package main
import "leaf"
func main(){println(leaf.Hook())}`)
	out, err := run(tool, "tool", "compile", "-complete", "-ownership", "-p", "main", "-importcfg", "imports", "main.go")
	if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("omitted global: %v %s", err, out)
	}
}

// Template instances are created before root selection. Only instances
// still reachable from the selected declarations have a body to verify.
func TestDependencyMethodInstances(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Value() int { return 42 }
func Size() int {var b strings.Builder;b.WriteString("go");return b.Len()}
func Other() int {var b strings.Builder;b.WriteByte('x');return b.Len()}
`)
	for _, expr := range []string{"leaf.Value()", "leaf.Size()+40", "leaf.Other()+41"} {
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if `+expr+`==42{println("ok")}}`)
		checkProfiles(t, dir, "ok\n")
	}
}

// A declaration can be needed solely to check an unused function in
// another package. Restore its body when any caller needs to run it.
func TestDependencySignatureOnlyBody(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
import "unsafe"
func init(){println("init")}
func Inc(n int)int{return n+1}
func Size(n uint)uintptr{return unsafe.Sizeof(n)}
`
	const bridge = `package bridge
import ("math/bits"; "example.org/check/leaf")
func Solve(n int)int{return leaf.Inc(n)}
func Hidden()uintptr{a,b:=bits.Div64(0,6,3);return leaf.Size(uint(a+b))}
`
	const main = `package main
import "example.org/check/bridge"
func main(){println(bridge.Solve(41))}
`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "bridge/bridge.go", bridge)
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, "init\n42\n")

	write(t, dir, "main.go", `package main
import ("example.org/check/bridge"; "example.org/check/leaf")
func main(){println(bridge.Solve(41),leaf.Size(1))}`)
	rejectProfilesWith(t, dir, `import of "unsafe" is unsupported`)
	write(t, dir, "main.go", main)
	write(t, dir, "bridge/bridge.go", bridge+"func init(){Hidden()}")
	rejectProfilesWith(t, dir, `import of "unsafe" is unsupported`)

	// Type checking must still diagnose an ill-typed call even when
	// neither its enclosing function nor the callee will execute.
	write(t, dir, "bridge/bridge.go", strings.Replace(bridge, "uint(a+b)", "int(a+b)", 1))
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot use") || !strings.Contains(out, "leaf.Size") {
		t.Fatalf("missing type error: %v %s", err, out)
	}
	write(t, dir, "bridge/bridge.go", bridge)
	checkProfiles(t, dir, "init\n42\n")
}

// A write-only callback registration needs no run-time storage. A
// reference from any other package must still see the same restriction
// when the registration package is served from the build cache.
func TestDependencyRegistration(t *testing.T) {
	dir := setup(t)
	write(t, dir, "hook/hook.go", `package hook
var Apply func(int)int
var Make func()any
func Local()int{return Apply(2)}
func init(){println("hook")}
`)
	write(t, dir, "register/register.go", `package register
import "example.org/check/hook"
func next(n int)int{return n+1}
func init(){
	println("before")
	hook.Apply=next
	hook.Make=func()any{return make(map[int]any)}
	println("after")
}
`)
	const main = `package main
import _ "example.org/check/register"
func main(){println("main")}`
	write(t, dir, "main.go", main)
	const want = "hook\nbefore\nafter\nmain\n"
	checkProfiles(t, dir, want)
	write(t, dir, "main.go", `package main
import _ "example.org/check/register"
import "example.org/check/client"
func main(){client.Use()}`)
	for _, tc := range []struct{ name, code string }{
		{"call", `println(hook.Apply(1))`},
		{"receiver package", `println(hook.Local())`},
		{"nil test", `println(hook.Make==nil)`},
		{"address", `p:=&hook.Apply;println(p==nil)`},
		{"copy", `f:=hook.Apply;println(f(3))`},
		{"closure", `defer func(){println(hook.Apply(1))}()`},
		{"non-init", `hook.Apply=func(n int)int{return n}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "client/client.go", `package client
import "example.org/check/hook"
func Use(){`+tc.code+`}`)
			rejectProfiles(t, dir)
		})
	}
	write(t, dir, "main.go", main)
	checkProfiles(t, dir, want)
}

func TestDependencyRegistrationEffects(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"call", `hook.Apply=factory()`},
		{"capture", `x:=7;hook.Apply=func(n int)int{return n+x}`},
		{"tuple", `hook.Apply,hook.Other=next,next`},
		{"branch", `if enabled(){hook.Apply=next}`},
		{"read", `hook.Apply=next;println(hook.Apply(1))`},
		{"alias", `p:=&hook.Apply;*p=next`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "hook/hook.go", `package hook
var Apply,Other func(int)int`)
			write(t, dir, "register/register.go", `package register
import "example.org/check/hook"
func enabled()bool{println("guard");return true}
func next(n int)int{return n+1}
func factory()func(int)int{println("effect");return next}
func init(){`+tc.code+`}`)
			write(t, dir, "main.go", `package main
import _ "example.org/check/register"
func main(){}`)
			rejectProfiles(t, dir)
		})
	}
}

// Changing only the origin of a writer must change the selected bodies
// in the archive. A matching method on a sibling dependency cannot
// supply the receiver when only a predeclared result crosses the call.
func TestDependencyArgumentSources(t *testing.T) {
	dir := setup(t)
	write(t, dir, "peer/peer.go", `package peer
type Writer int
func (Writer) Write(p []byte) (int,error) {
	m:=make(map[float64]int)
	m[0]=len(p)
	return m[0],nil
}
func Number() uint64 {return 42}
`)
	write(t, dir, "output/output.go", `package output
func Record(p []byte) {print(string(p))}
`)
	write(t, dir, "sink/sink.go", `package sink
import ("encoding/json"; "example.org/check/output"; "example.org/check/peer")
type file int
func (file) Write(p []byte)(int,error) {
	output.Record(p)
	return len(p),nil
}
func Run(){
	n:=peer.Number()
	enc:=json.NewEncoder(file(1))
	if err:=enc.Encode(n);err!=nil{println("failed")}
}
`)
	const src = `package main
import "example.org/check/sink"
func main(){sink.Run()}`
	write(t, dir, "main.go", src)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", `package main
import ("encoding/json";"example.org/check/peer";"example.org/check/sink")
func main(){
	sink.Run()
	if err:=json.NewEncoder(peer.Writer(1)).Encode(1);err!=nil{println("failed")}
}`)
	rejectProfilesWith(t, dir, "peer/peer.go:")
	write(t, dir, "main.go", src)
	compareOutputs(t, dir, "42\n")
}
