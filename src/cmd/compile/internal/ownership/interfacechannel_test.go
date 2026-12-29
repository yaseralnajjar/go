// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestInterfaceDelivery(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"exact assertion", `var v reader=code(42);println(v.(code))`, "42"},
		{"case snapshot", `var v any=code(42);switch x:=v.(type){case reader:v=code(1);println(x.Read());default:println(0)}`, "42"},
		{"case copy", `var v any=code(42);switch x:=v.(type){case code:v=code(1);println(x.Read());default:println(0)}`, "42"},
		{"composite order", `type result struct{x any;y int};ch:=make(chan result,1);go func(){i:=41;ch<-result{i,inc(&i)}}();r:=<-ch;println(r.x.(int),r.y)`, "42 42"},
		{"array copy", `ch:=make(chan [2]int,1);go func(){a:=[2]int{40,2};ch<-a;a[0]=0}();r:=<-ch;println(r[0]+r[1])`, "42"},
		{"local copy", `a:=reply{42,1};var v any=a;a.code=0;b,ok:=v.(reply);println(ok,b.code)`, "true 42"},
		{"distinct named types", `type other reply;var v any=reply{42,1};r,ok:=v.(other);println(ok,r.code,r.size)`, "false 0 0"},
		{"stale slot", `var v any=reply{3,7};v=4;n,ok:=v.(reply);println(n.code,n.size,ok)`, "0 0 false"},
		{"copy before change", `var v any=42;v=reply{2,3};s:=v;v=1;b,ok:=s.(reply);n,was:=v.(reply);println(ok,b.code,was,n.code)`, "true 2 false 0"},
		{"backedge", `var v any=reply{3,0};for i:=range 5{r,ok:=v.(reply);if ok{println(r.code);v=i}else{v=reply{i,0}}}`, "3\n1\n3"},
		{"switch", `var v any=42;for range 2{switch x:=v.(type){case reply:println(x.code);case int:println(x);default:println(-1)};v=reply{41,0}}`, "42\n41"},
		{"default", `var v any=reply{1,1};for range 2{switch v.(type){default:println(42);case bool,int:println(0)};v=true}`, "42\n0"},
		{"forward", `var x any=reply{40,2};println(score(x))`, "42"},
		{"stored", `type response struct{value any;err error};r:=response{42,nil};println(r.err==nil,r.value.(int))`, "true 42"},
		{"worker", `ch:=make(chan any);go func(){ch<-42}();v:=<-ch;println(v.(int))`, "42"},
		{"concurrent", `ch:=make(chan any,2);go func(){ch<-17}();go func(){ch<-25}();a:=<-ch;b:=<-ch;println(a.(int)+b.(int))`, "42"},
		{"wide", `ch:=make(chan any,1);go func(){ch<-reply{40,2}}();v:=<-ch;switch x:=v.(type){case reply:println(x.code+x.size);default:println(0)}`, "42"},
		{"matching fields", `type result struct{v any;err error};ch:=make(chan result,2);go func(){ch<-result{v:40};ch<-result{2,nil}}();r:=<-ch;q:=<-ch;println(r.err==nil&&q.err==nil,r.v.(int)+q.v.(int))`, "true 42"},
		{"field order", `type result struct{a any;b int;c any};ch:=make(chan result,1);go func(){i:=0;ch<-result{c:inc(&i),a:inc(&i),b:inc(&i)}}();r:=<-ch;println(r.a.(int),r.b,r.c.(int))`, "2 3 1"},
		{"omitted scalar", `type result struct{a any;b int};ch:=make(chan result,1);go func(){ch<-result{a:42}}();r:=<-ch;println(r.a.(int),r.b)`, "42 0"},
		{"message copy", `ch:=make(chan any,1);go func(){x:=reply{42,0};ch<-x;x.code=0}();v:=<-ch;r,ok:=v.(reply);println(r.code,ok)`, "42 true"},
		{"nonblocking result", `ch:=make(chan reply,1);go func(){ch<-reply{40,2}}();r:=<-ch;var v any=r;x,ok:=v.(reply);println(ok,x.code+x.size)`, "true 42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type reply struct{code,size int}
type code int
type reader interface{Read() int}
func(c code)Read() int{return int(c)}
func score(x any) int {v,ok:=x.(reply);if ok{return v.code+v.size};return -1}
func inc(p *int)int{*p++;return *p}
func main(){`+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestInterfaceDeliveryReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unproven assertion", `var v any=42;v=true;println(v.(int))`},
		{"wrong type", `type id int;var x any=id(42);println(x.(int))`},
		{"capture", `var x any=42;go func(){println(x.(int))}();x=17`},
		{"alias", `v:=42;var x any=&v;println(*x.(*int))`},
		{"mixed", `ch:=make(chan any,2);go func(){ch<-true;ch<-42}();v:=<-ch;println(v.(int))`},
		{"typed nil", `ch:=make(chan any,1);go func(){var p *int;ch<-p}();v:=<-ch;println(*v.(*int))`},
		{"close", `ch:=make(chan any,1);ch<-42;close(ch);v:=<-ch;w:=<-ch;println(v.(int),w.(int))`},
		{"channel alias", `ch:=make(chan any,2);alias:=ch;go func(){alias<-false}();ch<-42;v:=<-ch;println(v.(int))`},
		{"select", `ch:=make(chan any,2);select{case ch<-false:default:};ch<-42;v:=<-ch;println(v.(int))`},
		{"pointer field", `type R struct{v any};ch:=make(chan R,1);go func(){p:=new(int);ch<-R{p}}();v:=<-ch;println(*v.v.(*int))`},
		{"absent field", `type R struct{v any};ch:=make(chan R,2);go func(){ch<-R{};ch<-R{42}}();v:=<-ch;println(v.v.(int))`},
		{"same layout", `type id int;type R struct{v any};ch:=make(chan R,2);go func(){ch<-R{id(42)};ch<-R{42}}();v:=<-ch;println(v.v.(int))`},
		{"varying location", `type R struct{v,w any};ch:=make(chan R,2);go func(){ch<-R{v:42};ch<-R{w:42}}();v:=<-ch;println(v.w.(int))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
