// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestErrorComparison(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/source.go", "package leaf\n"+sentinels)
	write(t, dir, "main.go", `package main
import("errors";"io";"example.org/check/leaf")
func equal(a, b error) bool { return a==b }
func main(){
    if !errors.Is(nil,nil)||errors.Is(io.EOF,nil)||errors.Is(io.EOF,io.ErrUnexpectedEOF){return}
    if !errors.Is(leaf.ErrFirst,leaf.ErrFirst)||errors.Is(leaf.ErrFirst,leaf.ErrSecond){return}
    for i:=range 4{
        _,e:=leaf.Parse(i)
        if errors.Is(e,nil)!=(i==0)||errors.Is(nil,e)!=(i==0){return}
        if errors.Is(e,leaf.ErrFirst){
            if i!=1||e.Error()!="same"{return}
        }else if i==1{return}
        if errors.Is(leaf.ErrSecond,e)!=(i==2)||!equal(e,leaf.ErrFirst)&&(i==1){return}
    }
    e:=errors.New("EOF")
    if errors.Is(e,io.EOF)||errors.Is(e,nil)||!errors.Is(e,e){return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestErrorComparisonReject(t *testing.T) {
	check := func(t *testing.T, dir, src string) {
		t.Helper()
		write(t, dir, "main.go", src)
		rejectMessageProgram(t, dir, src)
	}
	for _, tc := range []struct{ name, src string }{
		{"indirect", `func main(){f:=errors.Is;fp:=&f;println((*fp)(io.EOF,nil))}`},
		{"unguarded", `func main(){var e error;if !errors.Is(e,io.EOF){println(e.Error())}}`},
		{"different fresh", `func get()error{return errors.New("EOF")};func main(){a,b:=get(),get();if errors.Is(a,b){println(io.EOF.Error())}}`},
		{"deferred", `func main(){defer errors.Is(io.EOF,nil)}`},
		{"side effects", `func match(a,b error)bool{println("effect");return a==b};func main(){if match(io.EOF,nil){println(errors.ErrUnsupported.Error())}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			check(t, dir, "package main\nimport(\"errors\";\"io\")\n"+tc.src)
		})
	}
	for _, hook := range []string{
		`func (e *detail) Is(target error)bool{return true}`,
		`func (e *detail) Unwrap()error{return nil}`,
		`func (e *detail) Unwrap()[]error{return nil}`,
	} {
		dir := setup(t)
		write(t, dir, "problem/problem.go", messageSource+hook)
		check(t, dir, `package main
import("errors";"io";"example.org/check/problem")
func main(){e:=problem.New("test");println(errors.Is(e,io.EOF))}`)
	}
}

// Equality is symmetric. The static side can be a snapshot of a
// mutable slot whose current value no longer has a unique tag.
func TestErrorIdentityFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("errors";"io")
func outcome(i int)error{
	if i==0{return nil}
	if i==1{return io.EOF}
	return errors.New("EOF")
}
func check(i int)bool{
	e:=outcome(i)
	want:=io.EOF
	if i==0{want=nil}
	old:=want
	want=outcome(2)
	if (e==old)!=(i!=2)||(old!=e)!=(i==2){return false}
	if old==want{return false}
	return e==nil||e.Error()=="EOF"
}
func main(){if check(0)&&check(1)&&check(2){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectErrorIdentityFlow(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"join", "x:=io.EOF;if b{x=fresh()};println(x==y)"},
		{"loop", "x:=io.EOF;for range 2{println(x!=y);x=fresh()}"},
		{"stale copy", "x:=io.EOF;x=fresh();z:=x;x=io.EOF;println(z==y)"},
		{"dynamic match", "x:=io.EOF;println(errors.Is(y,x))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import("errors";"io")
func fresh()error{return errors.New("EOF")}
func check(b bool){y:=fresh();`+tc.body+`}
func main(){check(true)}`)
			if tc.name == "dynamic match" {
				rejectProfiles(t, dir)
			} else {
				rejectProfilesWith(t, dir, "cannot compare error identities")
			}
		})
	}
}

func TestErrorIdentitySwap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("errors";"io")
func check(mask int)bool{
	x,y:=io.EOF,io.ErrClosedPipe
	z:=errors.New("EOF")
	a,b:=1,2
	for i:=0;i<6;i++{
		if x==z||y==z||(x==y)!=(a==b)||(x==io.EOF)!=(a==1){return false}
		if mask&(1<<i)!=0{
			x,y=y,x
			a,b=b,a
		}else{
			x,y=io.EOF,x
			a,b=1,a
		}
	}
	return true
}
func main(){for mask:=range 64{if !check(mask){return}};println("ok")}`)
	checkProfiles(t, dir, "ok\n")
}

func TestErrorConstructorIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("errors";"io")
func text()string{println("make");return "EOF"}
func main(){
	x:=io.EOF
	y:=errors.New(text())
	if x==y||y==x{return}
	x=nil
	println(y!=x)
}`)
	checkProfiles(t, dir, "make\ntrue\n")
	write(t, dir, "main.go", `package main
import("errors";"io")
func main(){
	x:=io.EOF
	y:=errors.New("EOF")
	y=x
	println(y==x)
}`)
	rejectProfiles(t, dir)
}
