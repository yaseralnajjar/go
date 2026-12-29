// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestReflectionStorage(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"alias", `
 type row struct { A int; B bool }
 r:=row{5,true}
 v:=reflect.ValueOf(&r).Elem()
 snap:=reflect.ValueOf(r)
 a:=v.FieldByName("A")
 r.A=12
 println(a.Int(),snap.Field(0).Int(),a.CanSet(),snap.CanSet())
 a.SetInt(33)
 v.Field(1).SetBool(false)
 println(r.A,r.B)
 v.Set(snap)
 println(r.A,r.B)
 v.SetZero()
 println(r.A,r.B)`, "12 5 true false\n33 false\n5 true\n0 false\n"},
		{"conversion", `
 type tiny int8
 var r struct {N tiny; Code uint16; Offset float32}
 p:=reflect.ValueOf(&r)
 v:=p.Elem()
 v.Field(0).SetInt(257)
 v.Field(1).SetUint(65538)
 v.Field(2).SetFloat(1.5)
 println(r.N,r.Code,r.Offset==1.5,v.Field(2).Float()==1.5)`, "1 2 true true\n"},
		{"nested", `
 type pair struct{ Count int64 }
 var x struct{ Items [2]pair }
 v:=reflect.ValueOf(&x).Elem().Field(0).Index(1)
 c:=v.Field(0)
 c.SetInt(32)
 x.Items[1].Count++
 println(c.Int(),x.Items[0].Count)
 c.SetZero()
 println(x.Items[1].Count)`, "33 0\n0\n"},
		{"access", `
 type inner struct{ Public uint }
 var x struct{inner; private inner}
 v:=reflect.ValueOf(&x).Elem()
 a:=v.Field(0);b:=v.Field(1)
 println(a.CanAddr(),a.CanSet(),a.CanInterface(),a.Field(0).CanSet(),b.Field(0).CanSet())
 a.Field(0).SetUint(4)
 println(x.Public)`, "true false false true false\n4\n"},
		{"embeddedarray", `
 type item struct { A int }
 type items [1]item
 var x struct{items; Values items}
 v:=reflect.ValueOf(&x).Elem()
 a:=v.Field(0).Index(0).Field(0)
 b:=v.Field(1).Index(0).Field(0)
 b.SetInt(17)
 println(a.CanAddr(),a.CanSet(),a.CanInterface(),b.CanSet(),x.Values[0].A)`, "true false false true 17\n"},
		{"loop", `
 var r struct{A int8;B int16;C int32}
 v:=reflect.ValueOf(&r).Elem()
 for i:=range v.NumField(){v.Field(i).SetInt(int64(256+i))}
 println(r.A,r.B,r.C)
 for i:=range v.NumField(){v.Field(i).SetZero()}
 println(r.A,r.B,r.C)`, "0 257 258\n0 0 0\n"},
		{"mixed", `
 var r struct{A int;B int}
 v:=reflect.ValueOf(&r).Elem()
 s:=reflect.ValueOf(r)
 for i:=range v.NumField(){println(v.Field(i).CanSet(),s.Field(i).CanSet())}
 for i:=range s.NumField(){println(s.Field(i).CanAddr(),v.Field(i).CanAddr())}`, "true false\ntrue false\nfalse true\nfalse true\n"},
		{"order", `
 var r struct{A int;B int}
 v:=reflect.ValueOf(&r).Elem()
 for i:=range v.NumField(){v.Field(i).SetInt(step(i))}
 println(r.A,r.B)`, "0\n1\n42 43\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "reflect"
func step(i int) int64 {println(i);return int64(i)+42}
func main(){`+tc.code+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestReflectionStorageReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"copy", "reflect.ValueOf(r).Field(0).SetInt(1)"},
		{"private", "v.Field(1).SetInt(1)"},
		{"private ancestor", "v.Field(2).Field(0).SetInt(1)"},
		{"embedded array", "type items [1]inner; var x struct{items};reflect.ValueOf(&x).Elem().Field(0).Index(0).Field(0).SetInt(1)"},
		{"private source", "v.Field(0).Set(v.Field(1))"},
		{"invalid field", "v.FieldByName(\"bad\").SetInt(1)"},
		{"wrong kind", "v.Field(0).SetUint(1)"},
		{"wrong type", "v.Field(0).Set(reflect.ValueOf(int32(1)))"},
		{"mixed access", "for i:=range 2{v.Field(i).SetInt(3)}"},
		{"outside", "for i:=range 4{v.Field(i).SetZero()}"},
		{"mutation", "for i:=range 1{i=2;v.Field(i).SetInt(1)}"},
		{"captured", "f:=func(){v.Field(0).SetInt(4)};f()"},
		{"escape", "println(v.Field(0).Interface())"},
		{"deferred", "defer v.Field(0).SetInt(4)"},
		{"nil", "var p *int;reflect.ValueOf(p).Elem().SetInt(3)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "reflect"
type inner struct{Value int}
type record struct{Count int; hidden int; private inner}
func main(){var r record;v:=reflect.ValueOf(&r).Elem();println(v.NumField());`+tc.code+`}`)
			rejectProfiles(t, dir)
		})
	}
}
