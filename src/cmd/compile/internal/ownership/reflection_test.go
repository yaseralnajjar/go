// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestReflectionDeclarations(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "reflect")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated declarations: %v %s", err, out)
	}
}

func TestReflectionArchive(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	args := []string{"tool", "compile", "-std", "-complete", "-ownership", "-p", "reflect", "-o", "decl.a", "decl.go"}
	const header = "package reflect\nimport \"unsafe\"\ntype Value struct{ptr unsafe.Pointer}\n"
	write(t, dir, "decl.go", header)
	must(goTool, args...)
	for _, body := range []string{
		"var v Value",
		"func init() {}",
		"type Type interface{Elem() Type}\nfunc TypeOf(any) Type\nfunc TypeFor[T any]() Type {println(1); return TypeOf((*T)(nil)).Elem()}",
		"type Type interface{Elem() Type}\nfunc TypeOf(any) Type\nfunc TypeFor[T any]() Type {return TypeOf((*int)(nil)).Elem()}",
		"func read() Value {return Value{}}",
		"//go:noescape\nfunc read() Value",
		"//go:linkname read other.read\nfunc read() Value",
	} {
		write(t, dir, "decl.go", header+body)
		out, err := run(goTool, args...)
		if err == nil || !strings.Contains(out, "ownership: static reflection") || strings.Contains(out, "internal compiler error") {
			t.Errorf("accepted or misdiagnosed %q: %v %s", body, err, out)
		}
	}
}

func TestReflectionQueries(t *testing.T) {
	dir := setup(t)
	write(t, dir, "schema/schema.go", `package schema
import "reflect"
func Field(x any) string {
 t:=reflect.TypeOf(x)
 f:=t.Field(0)
 return f.Tag.Get("json")
}
func Kind(x any) string {return reflect.TypeOf(x).Kind().String()}
func Width(x any) uintptr {return reflect.TypeOf(x).Size()}
func First(x any) int64 {return reflect.ValueOf(x).Field(0).Int()}`)
	write(t, dir, "main.go", `package main
import ("reflect";"example.org/check/schema")
type Row struct{ X int64 `+"`json:\"x,omitempty\"`"+`; Y bool }
func main() {
 r:=Row{42,true}
 v:=reflect.ValueOf(r)
 t:=v.Type()
 r.X=33
 println(t.String(),t.Name(),t.PkgPath(),t.NumField(),t.Field(1).Offset,t.Field(0).Type.Bits())
 println(t==reflect.TypeOf((*Row)(nil)).Elem(),t.Comparable(),v.Field(0).Int(),v.Field(1).Bool())
 println(schema.Field(r),schema.Kind(r),schema.Kind(byte(2)),schema.Width(r),schema.First(r))
 println(reflect.TypeOf(rune(3)).Name(),reflect.ValueOf("hello").String(),reflect.ValueOf("go").Len())
}`)
	checkProfiles(t, dir, "main.Row Row main 2 8 64\ntrue true 42 true\nx,omitempty struct uint8 16 33\nint32 hello 2\n")
}

func TestReflectionOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "reflect"
func step(n int)int {println(n);return n}
func main(){
 t:=reflect.TypeOf(step(1))
 println(t.Size(),t.Size())
 if step(2)==0 && reflect.TypeOf(step(3)).Kind()==reflect.Int {println("wrong")}
 println(reflect.TypeOf(step(4))==reflect.TypeOf(step(5)))
 reflect.TypeOf(step(6)).Name()
 reflect.ValueOf(step(7)).Int()
}`)
	checkProfiles(t, dir, "1\n8 8\n2\n4\n5\ntrue\n6\n7\n")
}

func TestReflectionFields(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "reflect"
type Count uint16
type Row struct{ A uint8 `+"`key:\"a\" label:\"1\"`"+`; B Count `+"`key:\"b\" label:\"2\"`"+`; C uint32 }
func main() {
 r:=Row{255,777,99999}
 t:=reflect.TypeOf(r)
 v:=reflect.ValueOf(r)
 r.A=0
 for i:=0;i<t.NumField();i++{
  println(t.Field(i).Name,t.Field(i).Offset,t.Field(i).Type.Kind().String(),t.Field(i).Tag.Get("key"),t.Field(i).Tag.Get("label"))
 }
 for i:=range v.NumField() {println(v.Field(i).Uint(),v.Field(i).Kind().String(),t.Field(i).IsExported())}
}`)
	checkProfiles(t, dir, "A 0 uint8 a 1\nB 2 uint16 b 2\nC 4 uint32  \n255 uint8 true\n777 uint16 true\n99999 uint32 true\n")
}

func TestReflectionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"captured", "t:=reflect.TypeOf(4);f:=func(){println(t.Name())};f()"},
		{"escaping", "r:=reflect.ValueOf(3);println(r.Interface())"},
		{"invalidKind", "println(reflect.ValueOf(3).Bool())"},
		{"nilType", "println(reflect.TypeOf(nil).Name())"},
		{"element", "println(reflect.TypeOf(3).Elem().Name())"},
		{"staticBounds", "println(reflect.ValueOf(Row{}).Field(2).Int())"},
		{"mixed", "r:=reflect.ValueOf(Row{});for i:=range 2{println(r.Field(i).Int())}"},
		{"long", "t:=reflect.TypeOf(Row{});for i:=range 3{println(t.Field(i).Name)}"},
		{"assigned", "t:=reflect.TypeOf(Row{});for i:=0;i<2;i++{i=2;println(t.Field(i).Name)}"},
		{"parallel", "t:=reflect.TypeOf(Row{});for i:=range 2{i,_=2,i;println(t.Field(i).Name)}"},
		{"address", "t:=reflect.TypeOf(Row{});for i:=range 2{p:=&i;*p=2;println(t.Field(i).Name)}"},
		{"mutable", "t:=reflect.TypeOf(Row{});t=reflect.TypeOf(1);println(t.NumField())"},
		{"defer", "t:=reflect.TypeOf(Row{});defer t.Name()"},
		{"borrow", "p:=new(int);q:=p;*q=2;println(reflect.ValueOf(p).Elem().Int())"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"reflect\"\ntype Row struct{X int;Y bool}\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordDecoderPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "packet/read.go", `package packet
import "encoding/binary"
type Pair struct{X,Y uint32}
func Read(b []byte) Pair {
 return Pair{binary.BigEndian.Uint32(b),binary.BigEndian.Uint32(b[4:])}
}`)
	const header = `package main
import "example.org/check/packet"
func main(){
 b:=make([]byte,8)
 b[3]=19
 b[7]=33
`
	write(t, dir, "main.go", header+`p:=packet.Read(b);println(p.X,p.Y)}`)
	checkProfiles(t, dir, "19 33\n")
	for _, arg := range []string{"b[:7]", "b[1:]", "b[:0:8]"} {
		write(t, dir, "main.go", header+"_=packet.Read("+arg+")}")
		rejectProfilesWith(t, dir, "cannot prove required slice length")
	}
}

func TestReflectionTypeFor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "schema/schema.go", `package schema
import "reflect"
type Request struct{ N int; Name string }
type Handler func(Request,...string)(uint32,error)
var req=reflect.TypeFor[Request]()
var typ=reflect.TypeFor[Handler]()
var shared=typ
func Report(){
 println(req.Field(0).Name,req.Field(1).Offset,req.Size(),req.Kind().String())
 println(typ.NumIn(),shared.NumOut(),typ.IsVariadic(),shared.In(0)==req,typ.In(1).Elem().Name(),shared.Out(1).Name())
}
func Width[T any]()uintptr{return reflect.TypeFor[T]().Size()}`)
	write(t, dir, "main.go", `package main
import ("reflect"; "example.org/check/schema")
type Reader interface{Read()int}
type State int
func(s *State)Read()int{return 42}
func step(n int)int{println(n);return n}
func main(){
 schema.Report()
 println(schema.Width[int](),schema.Width[bool](),schema.Width[*byte]())
 t:=reflect.TypeFor[Reader]()
 println(reflect.TypeFor[*State]().Implements(t),reflect.TypeFor[State]().Implements(t),reflect.TypeFor[*State]().AssignableTo(t))
 println(reflect.TypeFor[chan int]().AssignableTo(reflect.TypeFor[<-chan int]()),reflect.TypeFor[<-chan int]().ChanDir()==reflect.RecvDir)
 println(reflect.TypeFor[any]().Name()=="",reflect.TypeFor[any]()==reflect.TypeFor[interface{}]())
 println(reflect.TypeOf(step(1)).AssignableTo(reflect.TypeOf(step(2))))
}`)
	checkProfiles(t, dir, "N 8 24 struct\n2 2 true true string error\n8 1 8\ntrue false true\ntrue true\ntrue true\n1\n2\ntrue\n")
}

func TestReflectionTypeForReject(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"mutate", "var t=reflect.TypeFor[int]()", "t=reflect.TypeFor[bool](); println(t.Size())"},
		{"address", "var t=reflect.TypeFor[int]()", "p:=&t; *p=nil; println(t.Size())"},
		{"escape", "var t=reflect.TypeFor[int]()", "println(t)"},
		{"function", "", "f:=reflect.TypeFor[int];println(f().Name())"},
		{"shape", "func name[T any]()string{return reflect.TypeFor[T]().Name()}", "println(name[int]())"},
		{"pointerShape", "func width[T any]()uintptr{return reflect.TypeFor[T]().Elem().Size()}", "println(width[*int](),width[*byte]())"},
		{"identity", "func same[T any]()bool{return reflect.TypeFor[T]()==reflect.TypeFor[int]()}", "println(same[int]())"},
		{"signature", "", "println(reflect.TypeFor[func(int)]().In(1).Name())"},
		{"implements", "", "println(reflect.TypeFor[int]().Implements(reflect.TypeFor[int]()))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"reflect\"\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Use a GOROOT overlay so the probe imports the real internal/abi archive.
func TestReflectionABI(t *testing.T) {
	dir := setup(t)
	src := filepath.Join(testenv.GOROOT(t), "src")
	const probe = "ownershipmetadata"
	files := map[string]string{filepath.Join(src, probe, "query.go"): filepath.Join(dir, "query.txt")}
	overlay := "-overlay=" + filepath.Join(dir, "overlay.json")
	update := func() {
		spec, err := json.Marshal(map[string]map[string]string{"Replace": files})
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, "overlay.json", string(spec))
	}
	update()
	write(t, dir, "main.go", `package main
import "ownershipmetadata"
func main(){ownershipmetadata.Run()}`)
	const header = "package ownershipmetadata\nimport \"internal/abi\"\n"
	const query = header + `type Row struct{X int;Y bool}
func Run(){
 t:=abi.TypeFor[Row]()
 println(t.Size(),t.Align(),t.FieldAlign(),t.Kind()==abi.Struct,t.Pointers(),t.HasName(),t.IsDirectIface())
 println(t==abi.TypeOf((*Row)(nil)).Elem(),abi.TypeFor[any]().HasName(),abi.TypeFor[*Row]().IsDirectIface())
}`
	write(t, dir, "query.txt", query)
	for _, flags := range [][]string{{overlay}, {overlay, "-ownership"}, {overlay, "-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "16 8 8 true false true false\ntrue false true\n" {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
	}
	reject := func(want string) {
		t.Helper()
		out, err := build(t, dir, overlay, "-ownership", probe)
		if err == nil || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
			t.Errorf("expected %q: %v %s", want, err, out)
		}
	}
	for _, tc := range []struct{ body, want string }{
		{"if false { abi.NoEscape(nil) }", "ABI operation"},
		{"println(abi.TypeFor[int]())", "statically resolved"},
		{"println(abi.TypeOf(nil).Size())", "statically resolved"},
		{"_ = abi.TypeFor[int]", "direct static query"},
	} {
		write(t, dir, "query.txt", header+"func Run(){"+tc.body+"}")
		reject(tc.want)
	}
	files[filepath.Join(src, "internal", "abi", "ownership_init.go")] = filepath.Join(dir, "init.txt")
	write(t, dir, "init.txt", "package abi\nfunc init(){println(1)}")
	write(t, dir, "query.txt", query)
	update()
	reject("ABI metadata requires initialization")

	// An unused body in sort depends on internal/reflectlite, which
	// imports internal/abi. A type-only edge must preserve transitive
	// initialization, even though Search itself needs no reflection.
	write(t, dir, "main.go", `package main
import "sort"
func main(){println(sort.Search(4,func(i int)bool{return i>=2}))}`)
	out, err := build(t, dir, overlay, "-ownership")
	if err == nil || !strings.Contains(out, `type-only import "internal/reflectlite" requires initialization`) {
		t.Fatalf("lost transitive ABI initialization: %v %s", err, out)
	}
	checkProfiles(t, dir, "2\n")
}
