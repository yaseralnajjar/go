// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// Force the allocator past its small pools so mapping and release are
// independently observable, including the order of the two string drops.
func TestStringSnapshotLifetime(t *testing.T) {
	dir := setup(t)
	const prefix = `package main
const input="`
	const suffix = `"
`
	for _, tc := range []struct {
		name, code, events string
		sizes              []int
	}{
		{"bytes", `func main(){
			b:=make([]byte,8193)
			b[8192]=42
			s:=string(b)
			b[8192]=0
			if s[8192]==42 {println("pass")}
		}`,
			"A 1 write -1 -A", []int{8193}},
		{"views", `func check(s string){
			a:=s+s
			x:=a
			if len(x)>8193 {
				y:=x[8193:]
				z:=y
				if z==s {println("pass")}
			}
		}
		func main(){check(input)}`,
			"1 write -1", []int{16386}},
		{"view-call", `func tail(s string)string{
    if len(s)>=8193{return s[8193:]}
    return s
   }
   func main(){
    x:=input
    a:=x+x
    b:=tail(a)
    if b!=input{return}
    println("pass")
   }`, "1 -1 write", []int{16386}},
		{"view-fault", `func tail(s string)string{
    if len(s)>=8193{return s[8193:]}
    return s
   }
   func run(i int)int{
    x:=input
    a:=x+x
    b:=tail(a)
    return int(b[i])
   }
   func main(){
    defer func(){if recover()!=nil{println("pass")}}()
    run(8193)
   }`, "1 -1 write", []int{16386}},
		{"last-use", `func check(s string){
            a:=s+s
            n:=len(a)
            if n==16386 {println("pass")}
        }
        func main(){check(input)}`,
			"1 -1 write", []int{16386}},
		{"last-view", `func check(s string){
            a:=s+s
            x:=a
            if len(x)>8193 {
                y:=x[8193:]
                for range 3 {
                    if y!=s{return}
                }
            }
            println("pass")
        }
        func main(){check(input)}`,
			"1 -1 write", []int{16386}},
		{"list-capacity", `func check(s string){
			a:=s+s
			b:=s+s+s
			parts:=[]string{a,b}
			first:=parts[:1]
			alias:=first
			if len(first[0])!=16386{return}
			second:=alias[1:2]
			if len(second[0])!=24579{return}
			println("pass")
		}
		func main(){check(input)}`,
			"1 2 -2 -1 write", []int{16386, 24579}},
		{"last-overlap", `func check(s string){
            a:=s+s
            b:=s+s+s
            if len(a)==0{return}
            if len(b)==0{return}
            println("pass")
        }
        func main(){check(input)}`,
			"1 2 -1 -2 write", []int{16386, 24579}},
		{"last-sequential", `func check(s string){
            a:=s+s
            if len(a)==0{return}
            b:=s+s+s
            if len(b)==0{return}
            println("pass")
        }
        func main(){check(input)}`,
			"1 -1 2 -2 write", []int{16386, 24579}},
		{"last-worker", `func worker(c chan int){
            s:=input
            a:=s+s
            n:=len(a)
            c<-n
            c<-0
        }
        func main(){
            c:=make(chan int)
            go worker(c)
            x:=<-c
            if x==16386{println("pass")}
        }`,
			"A B 1 -1 write -B -A", []int{16386}},
		{"many", `func check(s string){
			a:=s+s+s+s+s+s+s
			if len(a)==57351 {println("pass")}
		}
		func main(){check(input)}`,
			"1 write -1", []int{57351}},
		{"overlap-panic", `func fail(s string) {
			a:=s+s
			b:=s+s+s
			if len(a)==0{return}
			if len(b)>0{panic(1)}
		}
		func main(){
			defer func(){if recover()!=nil{println("pass")}}()
			fail(input)
		}`, "1 2 -1 -2 write", []int{16386, 24579}},
		{"overlap-frame", `func buf()[]byte{return make([]byte,8193)}
		func main(){
			s:=input
			a:=s+s
			b:=buf()
			if copy(b,a)!=8193{return}
			if b[8192]=='q'{println("pass")}
		}`, "1 2 -1 write -2", []int{16386, 8193}},
		{"return", `func size(s string)int{
			a:=s+s
			b:=a+s
			return len(b)
		}
		func main(){if size(input)==24579{println("pass")}}`,
			"1 2 -1 -2 write", []int{16386, 24579}},
		{"loop", `func check(s string){
			for i:=range 4{
				a:=s+s
				if i==0{continue}
				if len(a)!=16386{return}
				if i==2{break}
			}
			println("pass")
		}
		func main(){check(input)}`,
			"1 -1 2 -2 3 -3 write", []int{16386, 16386, 16386}},
		{"panic", `func raise(s string){
			a:=s+s
			if len(a)==16386 {panic(1)}
		}
		func main(){
			defer func(){if recover()!=nil{println("pass")}}()
			raise(input)
		}`,
			"1 -1 write", []int{16386}},
		{"range", `func check(s string) {
			a:=s+"€"+s
			for i,r:=range a{
				if i<len(s){continue}
				if r=='€'{break}
				return
			}
			println("pass")
		}
		func main(){check(input)}`,
			"1 -1 write", []int{16389}},
		{"range-fault", `func check(s string) {
			a:=s+"€"+s
			for _,r:=range a{if r=='€'{panic(1)}}
		}
		func main(){
			defer func(){if recover()!=nil{println("pass")}}()
			check(input)
		}`,
			"1 -1 write", []int{16389}},
		{"range-cancel", `func worker(c chan int){
			s:=input
			a:="€"+s+s
			for _,r:=range a {c<-int(r)}
		}
		func main(){
			c:=make(chan int)
			go worker(c)
			x:=<-c
			if x=='€'{println("pass")}
		}`,
			"A B 1 write -1 -B -A", []int{16389}},
		{"cancel", `func worker(c chan int){ s:=input
			a:=s+s
			c<-len(a)
			c<-len(a)
		}
		func main(){
			c:=make(chan int)
			go worker(c)
			x:=<-c
			if x==16386{println("pass")}
		}`,
			"A B 1 write -1 -B -A", []int{16386}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", prefix+strings.Repeat("q", 8193)+suffix+tc.code)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestReturnedStringTrace(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"split views", `s:=leaf.Join(input,"");key,v:=leaf.Fields(s);if len(key)==1 && len(v)==8192{println("pass")}`, "1 write -1", []int{8193}},
		{"split final", `s:=leaf.Join(input,"");_,_,_,last:=leaf.Parts(s);if last==input{println("pass")}`, "1 write -1", []int{8193}},
		{"local transfer", `s:=leaf.ThroughLocal(input);if len(s)==16386{println("pass")}`, "1 write -1", []int{16386}},
		{"tuple replace", `x,y,err:=leaf.Branch(input,3);if err==nil && x==y && len(y)==8194{println("pass")}`, "1 2 3 -1 4 5 -2 -3 write -5 -4", []int{8194, 8194, 8195, 8194, 8194}},
		{"tuple siblings", `x,n,y:=leaf.Both(input);if n==1 && len(x)==8194 && len(y)==8195{println("pass")}`, "1 2 write -2 -1", []int{8194, 8195}},
		{"tuple aliases", `x,y:=leaf.Twice(input);if x==y && len(y)==8194{println("pass")}`, "1 2 write -2 -1", []int{8194, 8194}},
		{"tuple error", `x,y,err:=leaf.Read(input);if err==nil && len(x)==8193 && len(y)==8194{println("pass")}`, "1 2 write -2 -1", []int{8193, 8194}},
		{"tuple", `x,ok:=leaf.Pair(input,2);if ok && len(x)==8194{println("pass")}`, "1 write -1", []int{8194}},
		{"tuple copy", `x,ok:=leaf.Pair(input,1);if ok && x==input{println("pass")}`, "1 write -1", []int{8193}},
		{"tuple loop", `for range 2{n,x,ok:=leaf.Middle(input);if !ok || n!=1 || len(x)!=8194{return}};println("pass")`, "1 -1 2 -2 write", []int{8194, 8194}},
		{"tuple unwind", `defer func(){if recover()!=nil{println("pass")}}();x,ok:=leaf.Pair(input,2);if ok && len(x)==8194{panic(1)}`, "1 write -1", []int{8194}},
		{"tuple before unwind", `defer func(){if recover()!=nil{println("pass")}}();x,ok:=leaf.Pair(input,2);if !ok || len(x)!=8194{return};panic(1)`, "1 -1 write", []int{8194}},
		{"tuple forward", `x,ok:=leaf.RelayPair(input);if ok && len(x)==8194{println("pass")}`, "1 write -1", []int{8194}},
		{"tuple behind view", `x,ok:=leaf.Pair(input,2);if len(x)==0{return};v:=x[1:];if ok && len(v)==8193{println("pass")}`, "1 write -1", []int{8194}},
		{"tuple discard", `leaf.Pair(input,2);println("pass")`, "1 -1 write", []int{8194}},
		{"relay", `x:=leaf.Join(input,"");y:=leaf.Same(x);if leaf.Same(y)==input{println("pass")}`, "1 write -1", []int{8193}},
		{"generic skip", `x:=leaf.Join(input,"");v:=leaf.Skip(x,1);if len(v)==8192{println("pass")}`, "1 write -1", []int{8193}},
		{"generic split", `x:=leaf.Join(input,"");a,b,ok:=leaf.Split(x);if ok && a=="a" && len(b)==8192{println("pass")}`, "1 write -1", []int{8193}},
		{"generic split panic", `defer func(){if recover()!=nil{println("pass")}}();x:=leaf.Join(input,"");_,b,ok:=leaf.Split(x);if ok && len(b)==8192{panic(1)}`, "1 write -1", []int{8193}},
		{"generic relay", `x:=leaf.Join(input,"");y:=leaf.Relay(x);if y==input{println("pass")}`, "1 write -1", []int{8193}},
		{"generic view", `x:=leaf.Join(input,"!");if len(x)>0{part:=x[1:];v:=leaf.Relay(part);if len(v)==8193{println("pass")}}`, "1 write -1", []int{8194}},
		{"generic unwind", `defer func(){if recover()!=nil{println("pass")}}();x:=leaf.Join(input,"");y:=leaf.Relay(x);if y==input{panic(1)}`, "1 write -1", []int{8193}},
		{"mixed", `x:=leaf.Join(input,"");y:=leaf.Maybe(0,x);if y==x{println("pass")}`, "1 2 write -2 -1", []int{8193, 8193}},
		{"forward", `x:=leaf.Forward(input,input);if len(x)==16386{println("pass")}`, "1 write -1", []int{16386}},
		{"copy", `x:=leaf.Join(input,"");y:=leaf.Join("",x);if y==x{println("pass")}`, "1 2 write -2 -1", []int{8193, 8193}},
		{"loop", `for range 2{x:=leaf.Join(input,"x");if len(x)!=8194{return}};println("pass")`, "1 -1 2 -2 write", []int{8194, 8194}},
		{"unwind", `defer func(){if recover()!=nil{println("pass")}}();x:=leaf.Choose(true,input);if len(x)==8194{panic(1)}`, "1 write -1", []int{8194}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", stringFactories+genericStringViews+textTupleFunctions)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
const input="`+strings.Repeat("a", 8193)+`"
func main(){`+tc.body+`}`)
			compareOutputs(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				events := ownershipMappingTrace(t, filepath.Join(dir, "app"), "pass\n", tc.sizes...)
				// The debug call chain can require a separate stack.
				// Both the mapping and its matching release must enclose
				// the complete payload sequence.
				if events != tc.events && !(len(flags) == 2 && flags[1] == "-gcflags=all=-N -l" && events == "A "+tc.events+" -A") {
					t.Fatalf("%v: mapping events %q, want %q", flags, events, tc.events)
				}
			}
		})
	}
}

// The error holds a borrow of the snapshot. The input can change, and
// the snapshot must remain live through the final Error method call.
func TestErrorSnapshotLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "errors"
func main(){
 b:=make([]byte,8193)
 b[8192]=42
 s:=string(b)
 e:=errors.New(s)
 b[8192]=0
 if e!=nil&&e.Error()[8192]==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
	checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 write -1 -A", 8193)
}

// A result can take the complete source allocation immediately before
// its release. A private mapping can shrink to the exact length.
// A later write to the source still requires a separate copy.
func TestSizedSnapshotRelease(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct {
		name, src, events string
		sizes             []int
	}{
		{"take", `func copyBytes(s string)string{
 b:=make([]byte,len(s))
 copy(b,s)
 return string(b)
 }`, "1 write -1", []int{131073}},
		{"spare", `func copyBytes(s string)string{
 b:=make([]byte,0,len(s))
 if len(s)>131073{b=append(b,s[:131073]...)}
 return string(b)
 }`, "1 1=131073 write -1", []int{131074}},
		{"source", `func copyBytes(s string)string{
 b:=make([]byte,len(s))
 copy(b,s)
 x:=string(b)
 y:=x
 if len(b)>0{b[0]='b'}
 return y
 }`, "1 2 -1 write -2", []int{131073, 131073}},
		{"branch", `func copyBytes(s string)string{
 b:=make([]byte,0,len(s))
 if len(s)==131073{return s}
 b=append(b,s...)
 return string(b)
 }`, "1 2 -1 write -2", []int{131073, 131073}},
		{"replace", `import "strings"
 func copyBytes(s string)string{return strings.ReplaceAll(s,"a","b")}`, "1 write -1", []int{131073}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "a"
			if tc.name == "replace" {
				text = "b"
			}
			size := 131073
			if tc.name == "spare" {
				size++
			}
			src := "package main\n" + tc.src + "\nfunc main(){x:=copyBytes(\"" + strings.Repeat("a", size) + "\");if x==\"" + strings.Repeat(text, 131073) + "\"{println(\"pass\")}}"
			write(t, dir, "main.go", src)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				events := tc.events
				app := filepath.Join(dir, "app")
				// Both builds of the replacement loop now need a guarded
				// main stack. Verify its entry and its complete lifetime.
				if tc.name == "replace" {
					checkCPUEntry(t, app, "_stack", "v1")
					events = "A " + events + " -A"
				}
				checkOwnershipMappingTrace(t, app, events, tc.sizes...)
			}
		})
	}
}

func TestStringBytesRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(s string)string{
	b:=[]byte(s)
	if len(b)>0{b[0]='b'}
	return string(b)
}
func main(){
	s:="`+strings.Repeat("a", 131073)+`"
	t:=run(s)
	if len(s)==131073&&len(t)==131073&&s[0]=='a'&&t[0]=='b'&&t[131072]=='a'{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 write -1", 131073)
	}
}

// Each header borrows the same original allocation. Reading the second
// view after the first one's final use must keep that allocation live.
func TestSplitRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){
    x:="`+strings.Repeat("x", 65533)+`"
    s:=x+"."+ "end"
    first,last,ok:=strings.Cut(s,".")
    if !ok||first!=x{return}
    tail,has:=strings.CutPrefix(last,"e")
    if has&&tail=="nd"{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		events := "1 write -1"
		if len(flags) > 1 {
			events = "A " + events + " -A"
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), events, 65537)
	}
}

func TestNamedReceiverLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", receiverLibrary+headerInterfaces)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 b:=make(leaf.Bytes,8193)
 b.Put(42)
 w:=leaf.Word(b)
 leaf.Fill(b,0)
 s:=w[:1]
 if s.Count(42)==1&&b.Sum()==0&&leaf.Forward(w,b)==2*8193{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 write -1 -A", 8193)
	}
}

// Both cursors borrow one backing allocation. The second reads a
// nonzero-offset view after the first has finished. The write makes
// early and late drops observable independently of the result.
func TestReaderSnapshotLifetime(t *testing.T) {
	for _, tc := range []struct{ name, source, body, events string }{
		{"full", "s", `println("pass");consume(r)`, "1 write -1"},
		{"tail", "s[8193:]", `consume(r);println("pass")`, "1 -1 write"},
		{"alias", "s", `v:=s[8193:];other:=strings.NewReader(v);consume(r);println("pass");consume(other)`, "1 write -1"},
		{"branch", "s[8193:]", `if r.Len()==8193 {println("pass");consume(r);return};println("bad")`, "1 write -1"},
		{"loop", "s", `for range 3 {consume(r)};println("pass")`, "1 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("io";"strings")
func consume(r *strings.Reader){
 b:=make([]byte,4)
 n,e:=io.ReadFull(r,b)
 if e!=nil||n!=4||b[3]!='q'{println("bad")}
}
func check(input string){
 s:=input+input
 if len(s)!=16386{return}
 r:=strings.NewReader(`+tc.source+`)
 `+tc.body+`
}
func main(){check("`+strings.Repeat("q", 8193)+`")}`)
			checkProfiles(t, dir, "pass\n")
			for profile, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				entry, events := "", tc.events
				// The unoptimized read loop needs a guarded main stack.
				if profile == 1 {
					entry = "_stack"
					events = "A " + events + " -A"
				}
				checkCPUEntry(t, app, entry, "v1")
				checkOwnershipMappingTrace(t, app, events, 16386)
			}
		})
	}
}

// A closure copied from another package can retain an immutable header.
// Exercise the drop frontier on both sides of the last invocation.
func TestReturnedClosureLifetime(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"last", `if !f(){return};println("pass")`, "1 -1 write"},
		{"first", `println("pass");if !f(){println("bad")}`, "1 write -1"},
		{"loop", `for range 3 {if !f(){return}};println("pass")`, "1 -1 write"},
		{"branch", `if len(s)>8193{println("pass");if !f(){println("bad")};return};println("bad")`, "1 write -1"},
		{"shared", `g:=leaf.Bind(s);if !f(){return};println("pass");if !g(){println("bad")}`, "1 write -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Bind(s string)func()bool{return func()bool{return len(s)==16386&&s[16385]=='q'}}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(input string){
	s:=input+input
	f:=leaf.Bind(s)
	`+tc.body+`
}
func main(){check("`+strings.Repeat("q", 8193)+`")}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, 16386)
			}
		})
	}
}

func TestReaderResetLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, setup, body, events string
		size                           int
	}{
		{"discardText", "strings", "s:=input+input", `
 r:=strings.NewReader(s)
 if r.Len()!=16386{return}
 r.Reset(input)
 println("pass")
 if r.Len()!=8193{println("bad")}`, "1 -1 write", 16386},
		{"retainText", "strings", "s:=input+input", `
 r:=strings.NewReader(input)
 if r.Len()!=8193{return}
 r.Reset(s)
 println("pass")
 if r.Len()!=16386{println("bad")}`, "1 write -1", 16386},
		{"discardBuffer", "bytes", "s:=make([]byte,131073)", `
 r:=bytes.NewReader(s)
 if r.Len()!=131073{return}
 r.Reset(nil)
 println("pass")
 if r.Len()!=0{println("bad")}`, "1 -1 write", 131073},
		{"retainBuffer", "bytes", "s:=make([]byte,131073)", `
 r:=bytes.NewReader(nil)
 if r.Len()!=0{return}
 r.Reset(s)
 println("pass")
 if r.Len()!=131073{println("bad")}`, "1 write -1", 131073},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "`+tc.pkg+`"
func check(input string){
 `+tc.setup+tc.body+`
}
func main(){check("`+strings.Repeat("q", 8193)+`")}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.size)
			}
		})
	}
}

// After the reset, the saved interface uses the second allocation.
func TestReceiverAliasLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"io")
func main(){
 a:=make([]byte,131073)
 b:=make([]byte,131074)
 b[0]=42
 r:=bytes.NewReader(a)
 q:=r
 var input io.Reader=r
 if q.Len()!=131073{return}
 q.Reset(b)
 println("pass")
 buf:=make([]byte,1)
 n,e:=input.Read(buf)
 if n!=1||e!=nil||buf[0]!=42||r.Len()!=131073{println("bad")}
}`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 write -2", 131073, 131074)
	}
}

// The old buffer may die underneath a newer allocation. Direct uses of
// the original header and later readers of it both extend its lifetime.
func TestReaderResetOrder(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"replace", `println("pass")
 if r.Len()!=131074{println("bad")}`, "1 2 -1 write -2"},
		{"reuse", `println("pass")
 if r.Len()!=131074{return}
 r.Reset(a)
 if r.Len()!=131073{println("bad")}`, "1 2 write -2 -1"},
		{"write", `a[1]=42
 println("pass")
 if r.Len()!=131074||a[1]!=42{println("bad")}`, "1 2 write -2 -1"},
		{"loop", `for range 2 {if r.Len()!=131074||a[1]!=0{return}}
 println("pass")`, "1 2 -2 -1 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "bytes"
func main(){
 a:=make([]byte,131073)
 b:=make([]byte,131074)
 r:=bytes.NewReader(a)
 if r.Len()!=131073{return}
 r.Reset(b)
 `+tc.body+`
}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, 131073, 131074)
			}
		})
	}
}

// Use a dynamic length beyond the byte buffer pool. The original and
// the returned snapshot must have distinct, observable lifetimes.
func TestCapacityWindowRelease(t *testing.T) {
	for _, tc := range []struct {
		name, expr, minimum string
		panics              bool
	}{
		{"local", "string(p[1:len(p)-1])", "3", false},
		{"imported", "leaf.Middle(p)", "3", false},
		{"panic", "leaf.Middle(p)", "3", true},
		{"constant", "string(p[1:131072])", "131072", false},
		{"constant panic", "string(p[:131071])", "131071", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			preamble, imports, exit := "", "", `println("pass")`
			if strings.HasPrefix(tc.expr, "leaf.") {
				write(t, dir, "leaf/windows.go", snapshotWindows)
				imports = `import "example.org/check/leaf"`
			}
			if tc.panics {
				preamble = `defer func(){if recover()!=nil{println("pass")}}()`
				exit = "panic(1)"
			}
			write(t, dir, "main.go", `package main
`+imports+`
func run(input string) {
	`+preamble+`
	p:=[]byte(input)
	if len(p)<`+tc.minimum+`{return}
	s:=`+tc.expr+`
	p[1]='x'
	if len(s)==131071 && s[0]=='a' && p[1]=='x'{`+exit+`}
}
func main(){run("`+strings.Repeat("a", 131073)+`")}`)
			compareOutputs(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 write -2 -1", 131073, 131071)
			}
		})
	}
}

// Run three iterations normally and two before unwinding. Each takes
// one allocation for b. A live mutable source or a subrange needs a
// second allocation for the snapshot.
func TestLocalSnapshotTransfer(t *testing.T) {
	const buf = `b:=make([]byte,len(input));copy(b,input);`
	const snapshot = `text:=string(b);if text!=input{return 0}`
	for _, tc := range []struct {
		name, body  string
		total, peak uint64
	}{
		{"local", buf + snapshot, 5, 1},
		{"record", buf + `r:=Row{string(b)};if r.Text!=input{return 0}`, 5, 1},
		{"branch", `if fail{` + buf + snapshot + `}`, 2, 1},
		{"join", buf + `if fail{text:=string(b);b[0]='x';if text!=input{return 0}}else{b[0]='y'}`, 7, 2},
		{"write", buf + `text:=string(b);b[0]='x';if text!=input{return 0}`, 10, 2},
		{"slice", buf + `text:=string(b[1:]);if text!=input[1:]{return 0}`, 10, 2},
		{"short", buf + `b=b[:len(b)-1];text:=string(b);if text!=input[:len(input)-1]{return 0}`, 10, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Row struct{Text string}
func run(input string,fail bool)int{
 if len(input)==0{return 0}
 for i:=range 3{
  `+tc.body+`
  if fail&&i==1{panic(i)}
 }
 return 1
}
func checked(s string,fail bool)(r int){
 defer func(){if recover()!=nil{r= -1}}()
 return run(s,fail)
}
func main(){
 s:="`+strings.Repeat("a", 8193)+`"
 if checked(s,false)==1&&checked(s,true)== -1{println("ok")}
}`)
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
				if err != nil {
					return err
				}
				if stats.acquired != tc.total || stats.released != stats.acquired || stats.peakObjects != tc.peak {
					return fmt.Errorf("got %+v, want %d acquisitions and peak %d", stats, tc.total, tc.peak)
				}
				return nil
			})
		})
	}
}

// A failed trim must keep the original mapping live until the copy
// completes. Check the kernel's mappings independently of the ledger.
func TestSnapshotTrim(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Row struct{Text string}
func consume(input string,fail bool)int{
 if len(input)<65537{return 0}
 b:=make([]byte,len(input))
 copy(b,input)
 b=b[:65537]
 r:=Row{string(b)}
 if r.Text!=input[:65537]{return 0}
 if fail{panic(1)}
 return len(r.Text)
}
func run(input string,fail bool)(n int){
 defer func(){if recover()!=nil{n= -1}}()
 return consume(input,fail)
}
func main(){
 s:="`+strings.Repeat("abc", 65537)+`"
 if run(s,false)==65537&&run(s,true)== -1{println("ok")}
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		var sizes []uint64
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) { sizes = append(sizes, g.size) })
		if err != nil {
			return err
		}
		if stats.acquired != 2 || stats.released != 2 || stats.trims != 2 || stats.resizes != 0 || stats.peakObjects != 1 || len(sizes) != 2 || sizes[0] != 65537 || sizes[1] != 65537 {
			return fmt.Errorf("unexpected trim events %+v, sizes %v", stats, sizes)
		}
		return nil
	})
	trace := sliceTrace(t, dir)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		traceResizes(t, dir, trace, "native", "ENOMEM", "EPERM", "ENOSYS", "EINVAL")
	}
}

// Both snapshots remain live through the receiver, even if the caller
// makes no other use of them. The array can be reclaimed independently
// when the record is replaced. Unwind on either side of that boundary.
func TestMixedRecordLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "view/view.go", windowPackage)
	write(t, dir, "main.go", `package main
import "example.org/check/view"
func run(x string, fail int)(v int){
 defer func(){if recover()!=nil{v= -1}}()
 a:=x+x
 b:=x+x+x
 p:=make([]byte,131073)
 w:=view.New(a,p,b,0)
 v=w.Step()
 if fail==1{panic(1)}
 w.Reset(nil,a,0,b)
 if fail==2{panic(2)}
 return v+w.Step()
}
func main(){
 for range 97{
 if run("abc",0)!=167||run("abc",1)!= -1||run("abc",2)!= -1{return}
 }
 println("ok")
}`)
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		sizes := make(map[uint64]int)
		stats, err := readLedger(r, "ok\n", func(g generation, _ uint64) { sizes[g.size]++ })
		if err != nil {
			return err
		}
		const calls = 97 * 3
		if len(sizes) != 3 || sizes[6] != calls || sizes[9] != calls || sizes[131073] != calls || stats.acquired != stats.released || stats.peakObjects > 3 {
			return fmt.Errorf("releases %v, lifetimes %+v", sizes, stats)
		}
		return nil
	})
}

func TestTextTupleProjectionLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "strings"
func normalize(s string) string {return strings.TrimSpace(strings.ToLower(s))}
func main(){
 for range 128 {
  value:=normalize(%q)
  if len(value)!=131073 || value[0]!='a' || value[131072]!='z' {return}
 }
 println("done")
}`, " A"+strings.Repeat("B", 131071)+"Z "))
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		// Both the producer and its trimmed copy must be live while copying.
		if err == nil && (stats.acquired < 256 || stats.peakObjects < 2 || stats.peakObjects > 4) {
			return fmt.Errorf("unexpected projection lifetime: %+v", stats)
		}
		t.Logf("projected strings: %+v", stats)
		return err
	})
}
