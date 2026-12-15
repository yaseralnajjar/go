// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestStrconv(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"
func main(){
	if strconv.IntSize!=64 || strconv.FormatBool(true)!="true" || strconv.FormatBool(false)!="false" {return}
	min:=strconv.Itoa(-1<<63)
	max:=strconv.Itoa(1<<63-1)
	if max!="9223372036854775807" || min!="-9223372036854775808" {return}
	base:=1
	for range 19 {
		for j:=range 3 {
			n:=base-1+j
			a:=strconv.Itoa(n)
			b:=strconv.Itoa(-n)
			println(a)
			println(b)
		}
		base*=10
	}
	println(min)
	println(max)
}`)
	var want strings.Builder
	base := int64(1)
	for range 19 {
		for j := range 3 {
			n := base - 1 + int64(j)
			fmt.Fprintln(&want, n)
			fmt.Fprintln(&want, -n)
		}
		base *= 10
	}
	fmt.Fprintln(&want, int64(-1<<63))
	fmt.Fprintln(&want, int64(1<<63-1))
	checkProfiles(t, dir, want.String())
}

// Exercise all legal bases with a signed minimum, an unsigned maximum,
// and values on each side of the single-digit boundary.
func TestIntegerBases(t *testing.T) {
	dir := setup(t)
	var src, want strings.Builder
	src.WriteString(`package main
import "strconv"
func main(){
`)
	for base := 2; base <= 36; base++ {
		for _, n := range []int64{-1 << 63, -int64(base), -1, 0, int64(base) - 1, int64(base), 1<<63 - 1} {
			fmt.Fprintf(&src, "println(strconv.FormatInt(%d,%d))\n", n, base)
			fmt.Fprintln(&want, strconv.FormatInt(n, base))
		}
		fmt.Fprintf(&src, "println(strconv.FormatUint(1<<64-1,%d))\n", base)
		fmt.Fprintln(&want, strconv.FormatUint(1<<64-1, base))
	}
	src.WriteString("}\n")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}

func TestGuardedBase(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"
func guard(n int64,base int) {
	if base<2 || base>36 {return}
	println(strconv.FormatInt(n,base))
}
func both(n uint64,base int) {
	if 1<base && 37>base {
		println(strconv.FormatUint(n,base))
	}
}
func main(){
	for i:=range 35{
		b:=2+i
		println(strconv.FormatUint(1<<63,b))
		println(strconv.FormatInt(-1<<63,i+2))
	}
	for i:=range 40{
		guard(-173,i)
		both(65535,i)
	}
}`)
	var want strings.Builder
	for b := 2; b <= 36; b++ {
		fmt.Fprintln(&want, strconv.FormatUint(1<<63, b))
		fmt.Fprintln(&want, strconv.FormatInt(-1<<63, b))
	}
	for b := 2; b <= 36; b++ {
		fmt.Fprintln(&want, strconv.FormatInt(-173, b))
		fmt.Fprintln(&want, strconv.FormatUint(65535, b))
	}
	checkProfiles(t, dir, want.String())
}

func TestInvalidBaseProof(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "println(strconv.FormatInt(42,-2))"},
		{"append_low", "var a []byte;a=strconv.AppendInt(a,42,1)"},
		{"append_high", "var a []byte;a=strconv.AppendUint(a,42,37)"},
		{"append_negative", "var a []byte;a=strconv.AppendInt(a,42,-2)"},
		{"append_unbounded", "var a []byte;a=strconv.AppendInt(a,42,b)"},
		{"append_changed", "var a []byte;if b>=2&&b<=36{b+=1;a=strconv.AppendUint(a,1,b)}"},
		{"append_overflow", "var a []byte;if b>=2&&b<=1<<63-1{a=strconv.AppendInt(a,1,b+2)}"},
		{"append_alias", "var a []byte;p:=&b;if b>=2&&b<=36{*p=0;a=strconv.AppendInt(a,42,b)}"},
		{"upper", "for i:=range 36{println(strconv.FormatInt(42,i+2))}"},
		{"lower", "for i:=range 35{println(strconv.FormatInt(42,i+1))}"},
		{"changed", "for i:=range 35{i++;println(strconv.FormatInt(42,i+2))}"},
		{"overflow", "if b>=2 && b<=1<<63-1{println(strconv.FormatInt(42,b+2))}"},
		{"single_arm", "if b>=2 && b<=36{println(strconv.FormatInt(42,b))};println(strconv.FormatInt(42,b))"},
		{"wrong_edge", "if b<2||b>36{println(strconv.FormatInt(42,b))}"},
		{"disjunction", "if b>=2||b<=36{println(strconv.FormatInt(42,b))}"},
		{"other_parameter", "if b>=2 && b<=36{println(strconv.FormatInt(42,c))}"},
		{"reassigned", "if b>=2 && b<=36{b=0;println(strconv.FormatInt(42,b))}"},
		{"truncated", "if b>=2 && b<=256{println(strconv.FormatInt(42,int(byte(b))))}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"strconv\"\nfunc check(b,c int){"+tc.body+"}\nfunc main(){check(36,0)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove required integer") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want argument rejection: %v %s", err, out)
			}
		})
	}
}

func TestAppendIntegerBases(t *testing.T) {
	dir := setup(t)
	var src, want strings.Builder
	src.WriteString(`package main
import "strconv"
func main(){
	var b []byte
`)
	for base := 2; base <= 36; base++ {
		for _, n := range []int64{-1 << 63, -int64(base), -1, 0, int64(base) - 1, int64(base), 1<<63 - 1} {
			fmt.Fprintf(&src, "b=strconv.AppendInt(b,%d,%d);b=append(b,',')\n", n, base)
			want.WriteString(strconv.FormatInt(n, base))
			want.WriteByte(',')
		}
		fmt.Fprintf(&src, "b=strconv.AppendUint(b,1<<64-1,%d);b=append(b,';')\n", base)
		want.WriteString(strconv.FormatUint(1<<64-1, base))
		want.WriteByte(';')
	}
	src.WriteString("s:=string(b);println(s)\n}\n")
	want.WriteByte('\n')
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, want.String())
}
