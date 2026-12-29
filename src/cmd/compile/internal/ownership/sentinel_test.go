// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const sentinels = `import "errors"
var ErrEmpty=errors.New("")
var ErrFirst=errors.New("same")
var ErrSecond=errors.New("same")
var hidden=errors.New("hidden")
func Parse(i int) (n int,err error) {
    switch i{
    case 1: err=ErrFirst
    case 2: err=ErrSecond
    case 3: err=errors.New("same")
    case 4: err=ErrEmpty
    case 5: err=hidden
    default: n=i
    }
    return
}
func Valid(i int)error{
    if i==1{return ErrFirst}
    return nil
}
`

func TestSentinel(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nil", `if ErrEmpty==nil||nil==ErrSecond||hidden==nil{return}`},
		{"equal text", `if ErrFirst==ErrSecond||ErrFirst!=ErrFirst||ErrFirst.Error()!=ErrSecond.Error(){return}`},
		{"empty", `_,e:=Parse(4);if e!=ErrEmpty||e.Error()!=""||e==nil{return}`},
		{"fresh", `_,e:=Parse(3);if e==ErrFirst||ErrSecond==e||e==nil||e.Error()!="same"{return}`},
		{"private", `_,e:=Parse(5);if e!=hidden{return};if e.Error()!="hidden"{return}`},
		{"presence", `e:=Valid(1);if e==ErrFirst{if e.Error()!="same"{return}}else{return}`},
		{"reverse", `e:=Valid(1);if ErrFirst!=e{return};if e.Error()!="same"{return}`},
		{"reuse", `e:=Valid(0);if e==ErrFirst{return};e=Valid(1);if e!=ErrFirst{return};e=nil;if e!=nil{return}`},
		{"shadow", `e:=errors.New("same");if e==ErrFirst||ErrFirst==e||e.Error()!=ErrFirst.Error(){return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+sentinels+"func main(){"+tc.body+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestSentinelImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+sentinels)
	write(t, dir, "other/other.go", "package other\n"+sentinels)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Decode(i int)(int,error){return leaf.Parse(i)}
func First(i int)error{if i<0{return leaf.ErrFirst};return leaf.Valid(i)}
func Second(i int)bool {_,e:=Decode(i);return e==leaf.ErrSecond}
func Text()string{return leaf.ErrFirst.Error()}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/other";"example.org/check/mid")
func main(){
    if leaf.ErrFirst==other.ErrFirst||leaf.ErrFirst==leaf.ErrSecond{return}
    if mid.Text()!="same"||leaf.ErrEmpty.Error()!=""{return}
    if !mid.Second(2)||mid.Second(3){return}
    e:=mid.First(-1)
    if e!=leaf.ErrFirst||other.ErrFirst==e||e.Error()!="same"{return}
    for i:=range 6{
        _,f:=mid.Decode(i)
        if (f==nil)!=(i==0)||(f==leaf.ErrFirst)!=(i==1)||(leaf.ErrSecond==f)!=(i==2)||f==other.ErrFirst{return}
    }
    println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSentinelReject(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"local write", `func main(){ErrFirst=ErrSecond}`},
		{"init write", `func init(){ErrFirst=nil};func main(){}`},
		{"address", `func main(){p:=&ErrFirst;*p=nil}`},
		{"unchecked", `func main(){e:=Valid(0);if e!=ErrFirst{println(e.Error())}}`},
		{"wrong sentinel", `func main(){e:=Valid(0);if e==ErrFirst||e==nil{println(e.Error())}}`},
		{"other error", `func main(){e:=Valid(1);f:=Valid(0);if e==ErrFirst{println(f.Error())}}`},
		{"reassign", `func main(){e:=Valid(1);if e==ErrFirst{e=nil;println(e.Error())}}`},
		{"two results", `func main(){_,e:=Parse(3);_,f:=Parse(3);if e==f{return}}`},
		{"constructor effect", `func value() string {println("initialized");return "a"};var err=errors.New(value());func main(){println(err.Error())}`},
		{"call write", `func clearError(p *error){*p=nil};func main(){clearError(&ErrFirst)}`},
		{"parallel write", `func main(){ErrFirst,ErrSecond=ErrSecond,ErrFirst}`},
		{"dynamic", `var text="a";var err=errors.New(text);func main(){println(err.Error())}`},
		{"import write", `import "example.org/check/leaf";func main(){leaf.ErrFirst=nil}`},
		{"import pointer", `import "example.org/check/leaf";func main(){p:=&leaf.ErrFirst;*p=nil}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := "package main\n"
			if strings.HasPrefix(tc.source, "import") {
				write(t, dir, "leaf/leaf.go", "package leaf\n"+sentinels)
			} else {
				src += sentinels
			}
			write(t, dir, "main.go", src+tc.source)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected ownership rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestSentinelAlias(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "errors"
var Hidden=private
var private=errors.New("same")
var Other=errors.New("same")
func Failure()error{return private}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
var Copy=leaf.Hidden
var Alias=Copy
func Failure()error{return Alias}`)
	write(t, dir, "main.go", `package main
import("errors";"example.org/check/leaf";"example.org/check/relay")
var Alias=relay.Alias
func main(){
 a:=leaf.Failure()
 b:=relay.Failure()
 if a!=Alias||b!=leaf.Hidden||!errors.Is(relay.Copy,leaf.Hidden)||errors.Is(leaf.Other,Alias){return}
 if Alias==relay.Copy&&Alias!=leaf.Other{println(Alias.Error())}
}`)
	checkProfiles(t, dir, "same\n")
}

func TestSentinelAliasReject(t *testing.T) {
	for _, body := range []string{"alias=nil", "leaf.Err=nil", "change(&alias)", "change(&leaf.Err)"} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "errors"
var Err=errors.New("failure")`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
var alias=leaf.Err
func change(p *error){*p=nil}
func main(){`+body+`;println(alias==leaf.Err)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSentinelPanic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "errors"
var Empty=errors.New("")
`)
	write(t, dir, "main.go", `package main
import ("errors"; "example.org/check/leaf")
var local=errors.New("failure")
func fresh()*int{return new(int)}
func fail(empty bool){
 if empty{panic(leaf.Empty)}
 panic(local)
}
func run(empty bool){
 p:=fresh()
 *p=3
 defer func(){if recover()!=nil && *p==3 {println("ok")}}()
 fail(empty)
 println("bad")
}
func main(){run(false);run(true)}
`)
	checkProfiles(t, dir, "ok\nok\n")
}

func TestSentinelPanicReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unhandled", "panic(failure)"},
		{"identity", "defer func(){if recover()==failure{println(1)}}();panic(failure)"},
		{"payload", "defer func(){println(recover().(error).Error())}();panic(failure)"},
		{"replaced", "failure=nil;defer func(){recover()}();panic(failure)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "errors"
var failure=errors.New("stop")
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestSentinelByType(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type first struct{}
type second struct{}
func(first)Error()string{return "same"}
func(second)Error()string{return "same"}
var A error=first{}
var B error=first{}
var C error=second{}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.A==leaf.B,leaf.A!=leaf.C,leaf.A.Error())}`)
	checkProfiles(t, dir, "true true same\n")
}
