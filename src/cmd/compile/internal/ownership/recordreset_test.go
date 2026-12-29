// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestReaderReset(t *testing.T) {
	for _, tc := range []struct{ name, pkg, body, want string }{
		{"text", "strings", `
r:=strings.NewReader("ab")
a,e:=r.ReadByte()
println(a,e==nil,r.Len())
r.Reset("π")
u:=r.UnreadRune()
println(r.Len(),r.Size(),u!=nil)
b,n,f:=r.ReadRune()
println(b,n,f==nil,r.Len())
r.Reset("")
println(r.Len(),r.Size())
`, "97 true 1\n2 2 true\n960 2 true 0\n0 0\n"},
		{"bytes", "bytes", `
a:=make([]byte,8)
b:=make([]byte,3)
a[0]=41
b[0]=42
r:=bytes.NewReader(a)
x,e:=r.ReadByte()
println(x,e==nil,r.Len())
r.Reset(b)
a[0]++
y,f:=r.ReadByte()
println(y,f==nil,r.Len(),a[0])
r.Reset(b)
u:=r.UnreadByte()
println(r.Len(),u!=nil)
r.Reset(nil)
b[0]++
println(b[0],r.Len())
`, "41 true 7\n42 true 2 42\n3 true\n43 0\n"},
		{"view", "strings", `
x:="hello"
y:=x+x
r:=strings.NewReader(x)
println(r.Len())
if len(y)<2{return}
r.Reset(y[2:])
println(r.Len())
r.Reset(y)
println(r.Len())
`, "5\n8\n10\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \""+tc.pkg+"\"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordReset(t *testing.T) {
	dir := setup(t)
	write(t, dir, "cursor/cursor.go", `package cursor
type R struct{ text string; at int }
func New(s string)*R{return &R{s,3}}
func (r *R) Change(s string){*r=R{s,11}}
func (r *R) Step()int{r.at++;return r.at+len(r.text)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/cursor"
func main(){
	r:=cursor.New("ab")
	println(r.Step(),r.Step())
	r.Change("abc")
	println(r.Step(),r.Step())
	r.Change("z")
	println(r.Step())
}`)
	checkProfiles(t, dir, "6 7\n15 16\n13\n")
}

func TestRecordResetRejection(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias conflict", "q:=r;r.Reset(b);b[0]=1;println(q.Len())"},
		{"alias rebind", "q:=r;r.Reset(b);q=bytes.NewReader(a);println(q.Len())"},
		{"address", "p:=&r;r.Reset(b);println((*p).Len())"},
		{"capture", "f:=func()int{return r.Len()};r.Reset(b);println(f())"},
		{"captureAfter", "r.Reset(b);f:=func()int{return r.Len()};println(f())"},
		{"receiver", "replace(r,b);println(r.Len())"},
		{"deferredReader", "defer r.Len();r.Reset(b)"},
		{"defer", "defer r.Reset(b)"},
		{"go", "go r.Reset(b)"},
		{"branch", "if len(a)>0{r.Reset(b)};println(r.Len())"},
		{"loop", "for range 3{r.Reset(b);println(r.Len())}"},
		{"rebind", "r.Reset(b);r=bytes.NewReader(a);println(r.Len())"},
		{"overlap", "r.Reset(b);b[0]++;println(r.Len())"},
		{"slice", "r.Reset(b[1:]);println(r.Len())"},
		{"delayedInput", "r.Reset(source());println(r.Len())"},
		{"methodValue", "f:=r.Reset;f(b);println(r.Len())"},
		{"readIntoInput", "r.Reset(b);n,e:=r.Read(b);println(n,e==nil)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var helper string
			switch tc.name {
			case "receiver":
				helper = "func replace(r *bytes.Reader,b []byte){r.Reset(b)}"
			case "delayedInput":
				helper = "func source()[]byte{return make([]byte,2)}"
			}
			write(t, dir, "main.go", `package main
import "bytes"
`+helper+`
func main(){
	a:=make([]byte,4)
	b:=make([]byte,8)
	r:=bytes.NewReader(a)
	println(r.Len(),len(b))
	`+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordResetWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func work(out chan<- int){
 r:=strings.NewReader("abcd")
 n:=r.Len()
 r.Reset("def")
 out<-n+r.Len()
}
func main(){
 out:=make(chan int,2)
 go work(out)
 go work(out)
 a:=<-out
 b:=<-out
 println(a+b)
}`)
	checkProfiles(t, dir, "14\n")
}

func TestRecordResetBody(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"effect", "println(11);*r=R{s,1}"},
		{"read", "*r=R{s,r.at}"},
		{"retained", "*r=R{r.s,0}"},
		{"computed", "*r=R{s+s,0}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "cursor/cursor.go", `package cursor
type R struct{s string;at int}
func New(s string)*R{return &R{s,0}}
func (r *R) Change(s string){`+tc.body+`}
func (r *R) Step()int{r.at++;return r.at+len(r.s)}`)
			write(t, dir, "main.go", `package main
import "example.org/check/cursor"
func main(){
 r:=cursor.New("a")
 r.Change("xy")
 println(r.Step())
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordResetStaticAlias(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias capture", `q:=r;r.Reset("abc");f:=func()int{return q.Len()};println(f())`},
		{"equality", `q:=r;r.Reset("abc");println(q==r)`},
		{"defer", `defer r.Len();r.Reset("abc")`},
		{"capture", `f:=func()int{return r.Len()};r.Reset("abc");println(f())`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "strings"
func main(){r:=strings.NewReader("one");`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// A reset changes the record, not the address stored by its aliases.
// Alternate the receiver used for replacement and read through a copy
// made before either replacement.
func TestRecordAliasReset(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("bytes";"strings";"io")
func main(){
 a:=make([]byte,4)
 b:=make([]byte,8)
 b[0]=42
 r:=bytes.NewReader(a)
 q:=r
 var saved io.Reader=q
 input:=saved
 r.Reset(b)
 a[0]=7
 println(q.Len())
 buf:=make([]byte,1)
 n,e:=input.Read(buf)
 println(n,e==nil,buf[0],r.Len())
 q.Reset(a)
 b[0]++
 m,err:=saved.Read(buf)
 println(m,err==nil,buf[0],r.Len())
 text:=strings.NewReader("one")
 other:=text
 text.Reset("abc")
 println(other.Len())
 other.Reset("longer")
 println(text.Len())
}`)
	checkProfiles(t, dir, "8\n1 true 42 7\n1 true 7 3\n3\n6\n")
}

func TestStoredRecordLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "q.Reset(b);b[0]=2;input.Read(out)"},
		{"destination", "r.Reset(b);input.Read(b)"},
		{"delayed", "defer input.Read(out)"},
		{"capture", "f:=func(){input.Read(out)};r.Reset(b);f()"},
		{"replace", "input=bytes.NewReader(b);input.Read(out)"},
		{"source", "a[0]=1;input.Read(out)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("bytes";"io")
func main(){
 a:=make([]byte,4)
 b:=make([]byte,8)
 out:=make([]byte,1)
 r:=bytes.NewReader(a)
 q:=r
 var input io.Reader=q
 println(len(b),len(out))
 `+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}
