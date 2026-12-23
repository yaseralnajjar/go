// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestPublicParsers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("errors";"strconv")
func signed(s string,b,k int){
	x,e:=strconv.ParseInt(s,b,k)
	println(x,e==nil,errors.Is(e,strconv.ErrSyntax),errors.Is(e,strconv.ErrRange),e==strconv.ErrRange)
}
func main(){
	signed("-0x_80",0,8)
	signed("128",10,8)
	signed("-129",10,8)
	signed("1__0",0,64)
	signed("12",1,32)
	signed("12",10,65)
	x,err:=strconv.ParseUint("18446744073709551616",10,64)
	println(x,errors.Is(err,strconv.ErrRange))
	y,e:=strconv.Atoi(" 123")
	println(y,errors.Is(e,strconv.ErrSyntax))
	b,bad:=strconv.ParseBool("TRUE")
	println(b,bad==nil)
	f,fail:=strconv.ParseBool("yes")
	println(f,errors.Is(fail,strconv.ErrSyntax))
}`)
	checkProfiles(t, dir, `-128 true false false false
127 false false true false
-128 false false true false
0 false true false false
0 false false false false
0 false false false false
18446744073709551615 true
0 true
true true
false true
`)
}

func TestErrorAdapter(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "errors"
var bad=errors.New("bad")
var other=errors.New("other")
func check(i int)(int,error){if i<0{return i,bad};return i,nil}
func annotate(i int,err error)error{
	println(i)
	i++
	if err==bad{return other}
	return err
}
func a(i int)(int,error){n,e:=check(i);return n,annotate(n,e)}
func b(i int)(int,error){n,e:=check(i);return n,annotate(n,e)}
func main(){
	n,e:=a(-2)
	println(n,e==other)
	m,f:=b(4)
	println(m,f==nil)
}`)
	checkProfiles(t, dir, "-2\n-2 true\n4\n4 true\n")
}

func TestErrorAdapterReject(t *testing.T) {
	for _, tc := range []struct{ name, body, ret string }{
		{"rebind", "e=nil;return e", "n,wrap(e)"},
		{"alias", "p:=&e;*p=nil;return e", "n,wrap(e)"},
		{"defer", "defer println(1);return e", "n,wrap(e)"},
		{"prefix", "println(2);return e", "side(n),wrap(e)"},
		{"capture", "f:=func(){e=nil};f();return e", "n,wrap(e)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "errors"
var bad=errors.New("bad")
func side(n int)int{println(n);return n}
func check()(int,error){return 1,bad}
func wrap(e error) error{`+tc.body+`}
func call()(int,error){n,e:=check();return `+tc.ret+`}
func main(){n,e:=call();println(n,e==nil)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestUnrelatedErrorMethod(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import("errors";"strconv")
func main(){e:=errors.New("oops");s:=strconv.Itoa(1);println(s,e.Error())}`)
	checkProfiles(t, dir, "1 oops\n")
	write(t, dir, "main.go", `package main
import "strconv"
func main(){e:=&strconv.NumError{Func:"Atoi",Num:"x",Err:strconv.ErrSyntax};println(e.Error())}`)
	rejectProfiles(t, dir)
}
