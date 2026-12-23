// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

func TestErrorCodes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "code/code.go", `package code
type Code int
const (A Code=iota; B; C)
func (c Code) Error() string {
	switch c {
	case A: return ""
	case B,C: return "shared"
	}
	return "unknown"
}
func Read(i int)(int,error) {
	switch i {
	case 0: return i,A
	case 1: return i,B
	case 2: return i,C
	case 3: return i,Code(-1)
	}
	return i,nil
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/code";"errors")
type Code int
func (Code) Error()string{return "shared"}
type Flag bool
func (f Flag) Error()string{switch f{case false:return "off";default:return "on"}}
func flag()error{return Flag(false)}
func main(){
	for i:=range 5{
		v,e:=code.Read(i)
		if e==nil{println(v,"ok");continue}
		println(v,e.Error(),e==code.A,code.B==e,errors.Is(e,code.C),e==Code(1))
	}
	e:=flag()
	if e!=nil {println(e.Error(),e==Flag(false))}
}`)
	checkProfiles(t, dir, "0  true false false false\n1 shared false true false false\n2 shared false false true false\n3 unknown false false false false\n4 ok\noff true\n")
}

func TestErrorCodeReject(t *testing.T) {
	for _, tc := range []struct{ name, method string }{
		{"write", `func (c Code) Error()string{n++;return "bad"}`},
		{"init", `func (c Code) Error()string{switch n++;c{case 1:return "bad"};return ""}`},
		{"side effect", `func (c Code) Error()string{switch c{case next():return "bad"};return ""}`},
		{"custom match", `func(Code)Error()string{return "bad"};func(Code)Is(error)bool{return true}`},
		{"cause", `func(Code)Error()string{return "bad"};func(Code)Unwrap()error{return nil}`},
		{"panic", `func(Code)Error()string{panic(1)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Code int
var n int
func next()Code{n++;return 1}
`+tc.method+`
func read()error{return Code(1)}
func main(){e:=read();if e!=nil{println(e.Error(),n)}}`)
			rejectProfilesWith(t, dir, "ownership:")
		})
	}
}

// Compile the actual upstream parsers in a separate module. This covers
// their error ABI, cursor and radix proofs independently of the float
// conversion and assembly dependencies of the full standard package.
func TestParserSources(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"atoi.go", "atob.go"} {
		src, err := os.ReadFile(filepath.Join(testenv.GOROOT(t), "src", "internal", "strconv", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, "parse/"+file, string(src))
	}
	write(t, dir, "main.go", `package main
import "example.org/check/parse"
func parse(s string,base,bits int){
	n,e:=strconv.ParseInt(s,base,bits)
	if e!=nil{println(n,e.Error(),e==strconv.ErrRange)}else{println(n)}
}
func main(){
	parse("0xff",0,8)
	parse("-128",10,8)
	parse("0x_1f",0,8)
	parse("-12x",10,16)
	parse("",10,32)
	parse("9",1,1)
	parse("2",10,65)
	n,e:=strconv.Atoi("+42")
	if e==nil{println(n)}
	v,err:=strconv.ParseBool("True")
	if err==nil{println(v)}
}`)
	checkProfiles(t, dir, "127 value out of range true\n-128\n31\n0 invalid syntax false\n0 invalid syntax false\n0 invalid base false\n0 invalid bit size false\n42\ntrue\n")
}
