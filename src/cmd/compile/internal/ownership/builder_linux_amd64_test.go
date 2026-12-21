// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Method names and signatures cannot certify the effects of a body.
func TestBuilderTemplateReject(t *testing.T) {
	testBuilderTemplateReject(t, "strings", "strings.Builder", "ownership_builder.go")
}

func TestBytesBufferTemplateReject(t *testing.T) {
	testBuilderTemplateReject(t, "bytes", "bytes.Buffer", "ownership_buffer.go")
}

func testBuilderTemplateReject(t *testing.T, pkg, typ, file string) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "`+pkg+`"
func main(){
	var b `+typ+`
	n,e:=b.WriteString("abc")
	b.WriteRune('π')
	b.WriteByte(1)
	s:=b.String()
	b.Reset()
	if n==3&&e==nil&&len(s)==6&&b.Len()==0{println("ok")}
}`)
	for _, tc := range []struct{ name, old, new string }{
		{"effect", "b.buf = append(b.buf, c)", "println(c);b.buf = append(b.buf, c)"},
		{"altered byte", "append(b.buf, c)", "append(b.buf, c+1)"},
		{"altered count", "return len(s), nil", "return len(s)+1, nil"},
		{"altered reset", "b.buf[:0]", "b.buf[:1]"},
		{"altered result", "return string(b.buf)", `return "wrong"`},
		{"altered rune", "utf8.AppendRune(b.buf, r)", "utf8.AppendRune(b.buf, r+1)"},
		{"short rune count", "len(b.buf) - n", "len(b.buf) - n - 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overlay := packageSourceOverlay(t, pkg, file, [2]string{tc.old, tc.new})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") || strings.Contains(out, "panic:") {
				t.Fatalf("expected a checked rejection, got %v %s", err, out)
			}
		})
	}
}

func TestBytesBufferViewBody(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bytes"
func main(){var b bytes.Buffer;b.WriteByte(1);println(len(b.Bytes()))}`)
	for _, body := range []string{"return b.buf[:0]", "println(1); return b.buf", "return nil"} {
		overlay := packageSourceOverlay(t, "bytes", "ownership_buffer.go", [2]string{"return b.buf }", body + " }"})
		if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") || strings.Contains(out, "panic:") {
			t.Fatalf("expected rejection of %q, got %v %s", body, err, out)
		}
	}
}

func TestBuilderForwardBody(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("io";"bytes")
func main(){
 var b bytes.Buffer
 n,e:=io.WriteString(&b,"abc")
 if n==3&&e==nil{println("ok")}
}`)
	for _, tc := range []struct{ name, pkg, file, from, to string }{
		{"write count", "bytes", "ownership_buffer.go", "return len(s), nil", "return len(s)+1, nil"},
		{"write payload", "bytes", "ownership_buffer.go", "append(b.buf, s...)", "append(b.buf, s[1:]...)"},
		{"changed argument", "io", "ownership.go", "return sw.WriteString(s)", "return sw.WriteString(s[1:])"},
		{"extra effect", "io", "ownership.go", "return sw.WriteString(s)", "println(s);return sw.WriteString(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.from, tc.to})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") || strings.Contains(out, "panic:") {
				t.Fatalf("expected a checked rejection, got %v %s", err, out)
			}
		})
	}
}

func TestBuilderGrowBody(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func main(){var b strings.Builder;b.Grow(4);println(b.Len())}`)
	for _, change := range [][2]string{
		{"make([]byte, n)", "make([]byte, n+1)"},
		{")[:len(b.buf)]", ")[:cap(b.buf)]"},
		{"b.buf = append(b.buf, make", "println(n);b.buf = append(b.buf, make"},
	} {
		overlay := packageSourceOverlay(t, "strings", "ownership_builder.go", change)
		if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("expected rejection for %q, got %v %s", change, err, out)
		}
	}
}
