// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func report(p *int) { if *p == 1 { println("evaluated") } }
func inner() {
	defer func() { if recover()!=nil { println("inner") } }()
	panic(false)
}
func f(i int) {
	n:=0
	defer report(&n)
	defer func() { if recover()!=nil { println("wrong") } }()
	defer println("after")
	defer func() { if recover()!=nil { println("caught") } }()
	defer inner()
	if i==1 { panic(next(&n)) }
	if i==2 { panic("value") }
	println("normal")
}
func main(){ f(0); f(1); f(2) }`)
	compareOutputs(t, dir, "normal\ninner\nafter\ninner\ncaught\nafter\nevaluated\ninner\ncaught\nafter\n")
}

func TestLocalRecoveryReject(t *testing.T) {
	const guard = `defer func(){ if recover()!=nil { println("caught") } }();`
	for _, tc := range []struct{ name, code, want string }{
		{"unprotected caller", "func fail(){panic(1)};func f(){" + guard + "fail()};func main(){f();fail()}", "call to panicking helper requires"},
		{"late caller", "func fail(){panic(1)};func main(){fail();" + guard + "}", "call to panicking helper requires"},
		{"exported", "func Fail(){panic(1)};func main(){" + guard + "Fail()}", "panic requires"},
		{"recursive", "func fail(i int){if i==0{panic(1)};fail(i-1)};func main(){" + guard + "fail(-1)}", "cannot be recursive"},
		{"mutually recursive", "func f(i int){g(i)};func g(i int){if i==0{panic(1)};f(i-1)};func main(){" + guard + "f(1)}", "cannot be recursive"},
		{"closure boundary", "func fail(){panic(1)};func main(){" + guard + "func(){fail()}()}", "call to panicking helper requires"},
		{"method boundary", "type I int;func fail(){panic(1)};func (I)f(){fail()};func main(){" + guard + "I(1).f()}", "call to panicking helper requires"},
		{"conditional defer without local guard", "func fail(){panic(1)};func f(b bool){if b{defer fail()}};func main(){" + guard + "f(true)}", "direct checked call"},
		{"goroutine", "func fail(){panic(1)};func main(){" + guard + "go fail()}", "goroutines are unsupported"},
		{"indirect", "func fail(){panic(1)};func main(){" + guard + "f:=fail;fp:=&f;(*fp)();fail()}", "ownership:"},
		{"unused", "func fail(){panic(1)};func main(){}", "panic requires"},
		{"deferred before guard", "func fail(){panic(1)};func f(){defer fail();" + guard + "};func main(){" + guard + "f()}", "direct checked call"},
		{"loop defer result", "func fail()int{panic(1)};func main(){" + guard + "for range 3{defer fail()}}", "direct checked call"},
		{"worker", "func fail(c chan int){panic(1)};func main(){" + guard + "c:=make(chan int);go fail(c)}", "panic requires"},
		{"short-circuit before guard", "func falseVar()bool{return false};func fail()int{panic(1)};func main(){_=falseVar() && fail()==0;" + guard + "}", "ownership:"},
		{"late", "func main(){panic(1);" + guard + "}", "panic requires"},
		{"conditional", "func main(){b:=true;if b{" + guard + "};panic(1)}", "panic requires"},
		{"owner payload", "func main(){" + guard + "p:=new(int); panic(p)}", "scalar or static string"},
		{"nil payload", "func main(){" + guard + "panic(nil)}", "scalar or static string"},
		{"owned result", "func f()*int{" + guard + "panic(1)};func main(){_=f()}", "panic requires"},
		{"handler can panic", "func main(){defer func(){ if recover()!=nil {panic(2)} }();panic(1)}", "panic requires"},

		{"payload escapes", "func main(){defer func(){if r:=recover();r!=nil{println(r)}}();panic(1)}", "ownership:"},
		{"payload forwarded", "func main(){defer func(){r:=recover();if r!=nil{panic(r)}}();panic(1)}", "ownership:"},
		{"conditional recovery", "func main(){b:=true;defer func(){if b&&recover()!=nil{println(1)}}();panic(1)}", "ownership:"},
		{"second use", "func main(){defer func(){if r:=recover();r!=nil && r!=nil{println(1)}}();panic(1)}", "ownership:"},
		{"argument panic", "func arg()int{panic(1)};func main(){defer func(x int){recover()}(arg());panic(2)}", "ownership:"},
		{"index argument", "func main(){i:=1;a:=[1]int{};defer func(x int){recover()}(a[i]);panic(2)}", "ownership:"},
		{"variadic recovery", "func main(){defer func(x ...int){recover()}(1,2);panic(1)}", "ownership:"},
		{"pointer argument call", "func arg()*int{panic(1)};func main(){defer func(x *int){recover();*x++}(arg());panic(1)}", "ownership:"},
		{"conditional discard", "func main(){b:=false;defer func(){if b{recover()}}();panic(1)}", "ownership:"},
		{"repeated discard", "func main(){defer func(){recover();recover()}();panic(1)}", "ownership:"},
		{"discard then panic", "func main(){defer func(){_=recover();panic(1)}();panic(1)}", "ownership:"},
		{"payload assigned", "func main(){defer func(){var p any;p=recover();println(p)}();panic(1)}", "ownership:"},
		{"second recover", "func main(){defer func(){if recover()!=nil{println(1)}else{recover()}}();panic(1)}", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestEmptyRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func f() {
	defer func(){ if recover()!=nil {println("wrong")} }()
	defer func(){ if recover()!=nil {} }()
	panic(true)
}
func main(){ f(); println("pass") }`)
	compareOutputs(t, dir, "pass\n")
}

func TestRecoveryDrainsRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func report(n int) { if n==1 {println("one")}; if n==0 {println("zero")} }
func main() {
	defer func(){ if recover()!=nil { println("caught") } }()
	for i:=range 3 {
		defer report(i)
		if i==1 { panic(i) }
	}
}`)
	compareOutputs(t, dir, "one\nzero\ncaught\n")
}

func TestUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func raise(i int) {
	defer println("raise")
	if i == 1 { panic("error") }
	if i == 2 { return }
	println("ok")
}
func relay(i int) {
	defer println("relay")
	raise(i)
	println("continued")
}
func caught(i int) {
	defer println("outer")
	defer func(){if recover()!=nil{println("caught")}}()
	relay(i)
	println("normal")
}
func main(){caught(1);caught(2);caught(0)}`)
	compareOutputs(t, dir, "raise\nrelay\ncaught\nouter\nraise\ncontinued\nrelay\nnormal\nouter\nok\nraise\ncontinued\nrelay\nnormal\nouter\n")
}

func TestUnwindResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func bump(x *int){*x++}
func raise(i int){if i==1{panic(false)}}
func Pair(i int)(x int, y bool){
	defer bump(&x)
	defer func(){if recover()!=nil{println("pair")}}()
	x=40
	y=true
	raise(i)
	return 1,false
}
func Zero()int{
	defer func(){if recover()!=nil{println("zero")}}()
	panic(2)
}
func Blank()(_ bool){
	defer func(){if recover()!=nil{println("blank")}}()
	raise(1)
	return true
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	x,y:=leaf.Pair(1)
	if x!=41||!y{return}
	x,y=leaf.Pair(0)
	if x!=2||y{return}
	if leaf.Zero()==0 && !leaf.Blank(){println("pass")}
}`)
	compareOutputs(t, dir, "pair\nzero\nblank\npass\n")
}

func TestRecoveryCaptures(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func bump(x *int){*x++}
func raise(i int){if i==1{panic(i)}}
func f(i int)(x int,failed bool){
	base:=10
	defer bump(&x)
	defer func(){if recover()!=nil{x=base+i;failed=true}}()
	defer bump(&base)
	base=20
	raise(i)
	if i==2 {panic(true)}
	return 2,false
}
func single(i int)(x int){
	defer func(){if recover()!=nil{x+=10}}()
	x=3
	raise(i)
	return
}
func main(){
	x,failed:=f(1)
	if x!=23||!failed{return}
	x,failed=f(0)
	if x!=3||failed{return}
	x,failed=f(2)
	if x!=24||!failed{return}
	if single(1)==13&&single(0)==3{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestUnwindControlFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func raise(i int){if i==1{panic(true)}}
func both(i int){
	raise(i)
	defer func(){if recover()!=nil{println("inner")}}()
	raise(1)
}
func advance(i *int){*i++;raise(*i)}
func report(i int){if i==0 {println("first")} else {println("second")}}
func run(i int){
	defer func(){if recover()!=nil{println("outer")}}()
	switch i {
	case 0: both(0);println("continued")
	case 1: both(1)
	case 2: if raise(1);true {println("bad")}
	case 3: switch raise(1);i{case 3:println("bad")}
	case 4: for raise(1);i<5;i++{println("bad")}
	case 5: for j:=0;j<3;advance(&j){continue}
	case 6: for j:=range 3{defer report(j);raise(j)}
	}
}
func main(){for i:=range 7{run(i)}}`)
	compareOutputs(t, dir, "inner\ncontinued\nouter\nouter\nouter\nouter\nouter\nsecond\nfirst\nouter\n")
}

// An importer can instantiate G without seeing the private status result.
// Reject the exposing package before publishing the archive.
func TestUnwindExport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func fail(){panic(1)}
func use(){defer func(){if recover()!=nil{}}();fail()}
func G[T any](){defer func(){if recover()!=nil{}}();fail()}`)
	out, err := build(t, dir, "-ownership", "./leaf")
	if err == nil || !strings.Contains(out, "fail cannot appear in package export data") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("export: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "app")); !os.IsNotExist(err) {
		t.Fatalf("unexpected archive: %v", err)
	}
	write(t, dir, "leaf/leaf.go", "package leaf\nfunc F() int { return 1 }")
	if out, err := build(t, dir, "-ownership", "./leaf"); err != nil {
		t.Fatalf("control build: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "app")); err != nil {
		t.Fatal(err)
	}
}

func TestUnwindDiagnostics(t *testing.T) {
	const prefix = `package main
func fail(){panic(1)}
func main(){
	defer func(){if recover()!=nil{}}()
`
	for _, tc := range []struct{ name, tail, want string }{
		{"call position", "go fail()}", "main.go:5:"},
		{"unrelated error", "fail()}\nvar g *int", "package variable g of type *int"},
		{"invalid sibling", "fail()}\nfunc Bad(){panic(2)}", "main.go:6:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.tail)
			out, err := build(t, dir, "-ownership")
			if err == nil || strings.Count(out, "ownership: ") != 1 || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want one diagnostic containing %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestRecoveryClosure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail(){panic(false)}
func main(){
	func(){
		defer func(){if recover()!=nil{println("caught")}}()
		fail()
		println("bad")
	}()
	println("continued")
}`)
	compareOutputs(t, dir, "caught\ncontinued\n")
}

func TestRecoveryBareReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fresh(n int)*int{p:=new(int);*p=n;return p}
func bump(x *int){*x++}
func read(n int)(out int){
	p:=fresh(n)
	out=*p
	return
}
func f()(out int){
	defer bump(&out)
	out=read(6)
	return
}
func main(){if f()==7{println("pass")}}`)
	compareOutputs(t, dir, "pass\n")
	out, err := build(t, dir, "-ownership", "-gcflags=example.org/check=-m=2")
	if err != nil || !strings.Contains(out, "verified release of p in read on 1 exits") {
		t.Fatalf("missing release proof: %v\n%s", err, out)
	}
}

func TestRecoveryCaptureBoundaries(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail(b bool){if b{panic(1)}}
func h(a,b bool,i int) {
	fail(a)
	defer func(){if recover()!=nil{if i==2{println("inner")}}}()
	i=2
	fail(b)
}
func run(a,b bool){
	defer func(){if recover()!=nil{println("outer")}}()
	h(a,b,0)
	println("returned")
}
type count int
func (n count) test(){
	defer func(){if recover()!=nil{if n==6{println("receiver")}}}()
	n++
	fail(true)
}
func main(){
	run(false,true)
	run(true,false)
	count(5).test()
	func(){
		x:=1
		defer func(){if recover()!=nil{println("bad");x=7}}()
		defer func(){if recover()!=nil{if x==1{println("captured")}}}()
		{x:=5;x++;_=x}
		fail(true)
	}()
}`)
	const want = "inner\nreturned\nouter\nreceiver\ncaptured\n"
	compareOutputs(t, dir, want)
	for _, flags := range []string{"-gcflags=all=-l", "-gcflags=all=-N -l"} {
		if out, err := build(t, dir, "-ownership", flags); err != nil {
			t.Fatalf("build %q: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("run %q: %v %q", flags, err, out)
		}
	}
}

func TestRecoveryCaptureRejections(t *testing.T) {
	const scalar = "recovery handler may capture only scalar slots"
	for _, tc := range []struct{ name, body, want string }{
		{"pointer", "x:=new(int);defer func(){if recover()!=nil{*x++}}();panic(1)", scalar},
		{"large array", "var x [129]byte;defer func(){if recover()!=nil{x[0]++}}();panic(1)", scalar},
		{"string", "x:=\"s\";defer func(){if recover()!=nil{println(x)}}();panic(1)", scalar},
		{"outer frame", "x:=1;func(){defer func(){if recover()!=nil{x++}}();panic(1)}()", scalar},
		{"nested literal", "x:=1;defer func(){if recover()!=nil{func(){x++}()}}();panic(1)", "cannot contain a nested function literal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+"}")
			out, err := build(t, dir, "-ownership")
			if err == nil || strings.Count(out, "ownership: ") != 1 || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want one diagnostic containing %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

// Cover every combination of a body panic, simultaneous failures in
// two recovery groups and a conditionally registered call. The decimal
// digits record the order of calls and changes to the named result.
func TestDeferredFailureOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func push(p *int, digit int){*p=*p*10+digit}
func step(p *int,digit int,fail bool){
	push(p,digit)
	if fail{panic(digit)}
}
func run(mask int)(r int){
	defer push(&r,9)
	defer func(){if recover()!=nil{r=r*10+8}}()
	defer step(&r,7,mask&16!=0)
	defer func(){if recover()!=nil{r=r*10+6}}()
	defer step(&r,5,mask&8!=0)
	defer push(&r,4)
	if mask&4!=0 {defer step(&r,3,mask&2!=0)}
	if mask&1!=0{panic(mask)}
	return 2
}
func main(){
	for i:=0;i<32;i++{
		want:=0
		if i&1==0 {want=2}
		if i&4!=0 {push(&want,3)}
		push(&want,4)
		push(&want,5)
		if i&9!=0||i&6==6 {push(&want,6)}
		push(&want,7)
		if i&16!=0{push(&want,8)}
		push(&want,9)
		if run(i)!=want {println("wrong");return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDeferredFailure(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"imported", `import "example.org/check/leaf"
func main(){defer func(){if recover()!=nil{println("caught")}}();defer leaf.Check(0);defer leaf.Check(1)}`, "caught\n"},
		{"division", `func div(n int){x:=10/n;if x==2{println("ok")}}
func main(){defer func(){if recover()!=nil{println("caught")}}();defer div(0);defer div(5)}`, "ok\ncaught\n"},
		{"saved", `func test(n int){if n==1{panic(1)}}
func main(){n:=1;defer func(){if recover()!=nil&&n==2{println("saved")}}();defer test(n);n++}`, "saved\n"},
		{"recursive", `func walk(n int){if n<=0{panic(1)};walk(n-1)}
func main(){defer func(){if recover()!=nil{println("caught")}}();defer walk(2);walk(3)}`, "caught\n"},
		{"conditional", `func fail(){panic(1)}
func run(b bool){defer func(){if recover()!=nil{println("caught")}}();if b{defer fail()}}
func main(){run(false);run(true)}`, "caught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", exportingValues)
			write(t, dir, "main.go", "package main\n"+tc.code)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDeferredFailureLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func check(i int){
	if i==0{println("zero")}
	if i==1{println("one");panic(i)}
	if i==2{println("two")}
	if i==3{println("three");panic(i)}
}
func run(stop int){
	defer println("end")
	defer func(){if recover()!=nil{println("caught")}}()
	for i:=range 4{
		if i==stop{return}
		defer check(i)
		if i==1{defer println("mark")}
		if stop==5 && i==2 {panic(i)}
	}
}
func main(){for _,i:=range [5]int{0,1,2,4,5}{run(i)}}`)
	checkProfiles(t, dir, "end\nzero\nend\nmark\none\nzero\ncaught\nend\nthree\ntwo\nmark\none\nzero\ncaught\nend\ntwo\nmark\none\nzero\ncaught\nend\n")
}

func TestRecoveryStatus(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"else", `
func run(fail bool){
 defer func(){if recover()!=nil{println("caught")}else{println("ok")}}()
 if fail{panic(1)}
}
func main(){run(false);run(true)}
`, "ok\ncaught\n"},
		{"named", `
func run(fail bool)(x int){
 defer func(){if r:=recover();r!=nil{x+=2}else{x++}}()
 x=40
 if fail{panic(1)}
 return
}
func main(){println(run(false));println(run(true))}
`, "41\n42\n"},
		{"separate", `
func run(fail bool){
 defer func(){r:=recover();if r==nil{println("ok");return};println("caught")}()
 if fail{panic("failed")}
}
func main(){run(false);run(true)}
`, "ok\ncaught\n"},
		{"normal", `
func run(fail bool){
 defer func(){if recover()==nil{println("normal")}}()
 defer func(){if recover()!=nil{println("caught")}else{println("return")}}()
 if fail{panic(1)}
}
func main(){run(false);run(true)}
`, "return\nnormal\ncaught\nnormal\n"},
		{"pending", `
func check(x int){if x==2{panic(1)}}
func run(x int){
 defer func(){if recover()!=nil{println("caught",x)}else{println("normal",x)}}()
 defer check(x)
 if x==3{panic(1)}
}
func main(){run(1);run(2);run(3)}
`, "normal 1\ncaught 2\ncaught 3\n"},
		{"conjunction", `
func next(x *int)bool{*x++;return true}
func run(fail bool){
 x:=0
 defer func(){if recover()!=nil && next(&x){println("failure")};println(x)}()
 if fail{panic(1)}
}
func main(){run(false);run(true)}
`, "0\nfailure\n1\n"},
		{"disjunction", `
func check()bool{println("checked");return false}
func run(fail bool){
 defer func(){if recover()!=nil || check(){println("failure")}else{println("success")}}()
 if fail{panic(1)}
}
func main(){run(false);run(true)}
`, "checked\nsuccess\nfailure\n"},
		{"range", `
func check(i int){if i==1{panic(i)}}
func run(n int){
 defer func(){if r:=recover();r!=nil{println("caught")}else{println("normal")}}()
 for i:=range min(n,4){defer check(i)}
}
func main(){run(1);run(3)}
`, "normal\ncaught\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestDiscardedRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fail(){panic("bad")}
func discard(){defer func(){recover()}();fail()}
func blank(){defer func(){_=recover()}();panic(1)}
func observe(b bool)(n int){
    defer func(){if recover()!=nil{n=90}else{n+=10}}()
    defer func(){_=recover();n++}()
    n=2
    if b{fail()}
    n=4
    return
}
func later()(n int){
    defer func(){recover();n+=5}()
    defer fail()
    return 2
}
func main(){
    discard()
    blank()
    if observe(false)==15&&observe(true)==13&&later()==7{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecoveryArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func set(n *int){*n=7}
func check(fail bool)(n int) {
    n=2
    v:=3
    defer func(old,initial,k int,flag bool){
        if recover()!=nil{
            if flag{n=1000*old+100*initial+10*n+v}
        }else{n=1000*k+100*old+10*n+v}
    }(n,v,4,fail)
    defer set(&n)
    v=9
    if fail{panic("bad")}
    return 1
}
func simple(){
    defer func(v int){if recover()!=nil{println(v)}}(42)
    panic(1)
}
func main(){if check(true)==2379&&check(false)==4279{simple()}}
`)
	checkProfiles(t, dir, "42\n")
}
