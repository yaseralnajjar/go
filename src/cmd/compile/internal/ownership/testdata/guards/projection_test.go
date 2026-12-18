// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64

package guards

import (
	"fmt"
	"strings"
	"testing"
)

// Vary the order and distance between two live parts of the same
// allocation. Pack all four cells so a write to any other part also
// changes the trace. Run both paths of each generated function.
func TestProjectionLiveness(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\ntype quad struct{a,b,c,d int}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, layout := range []struct {
		typ   string
		parts [4]string
	}{
		{"quad", [4]string{".a", ".b", ".c", ".d"}},
		{"[4]int", [4]string{"[0]", "[1]", "[2]", "[3]"}},
	} {
		for _, x := range layout.parts {
			for _, y := range layout.parts {
				if x == y {
					continue
				}
				for _, bind := range []string{"q:=p", "r:=p;q:=r"} {
					for _, form := range []string{
						"p%[1]s=12;q%[2]s=30",
						"p%[1]s=12;q%[2]s=p%[1]s+1",
						"q%[1]s=2;p%[1]s+=10;q%[2]s++",
						"if flag{p%[1]s=12;q%[2]s=30}else{p%[2]s=4;q%[1]s=17}",
						"if flag{p%[1]s=12}else{q%[1]s=20};q%[2]s++",
						"for range 3{p%[1]s+=4;q%[2]s+=10}",
						"p%[1]s=12;a:=q;b:=a;b%[2]s=30",
						"if flag{p%[1]s=12;a:=q;a%[2]s=30}else{p%[2]s=4;b:=q;b%[1]s=17}",
						"for range 3{p%[1]s+=4;a:=q;a%[2]s+=10}",
						"a,b:=q,q;a%[1]s=12;b%[2]s=30",
						"a:=q;b:=p;a%[1]s=12;b%[2]s=30",
						"a:=q;b:=a;c:=p;for range 3{b%[1]s+=4;c%[2]s+=10}",
						"a,b:=q,q;if flag{a%[1]s++}else{b%[2]s++};a%[1]s++;b%[2]s++",
					} {
						id := len(cases)
						body := "p:=new(" + layout.typ + ");" + bind + ";" + fmt.Sprintf(form, x, y)
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(flag bool)int{%s;return ", id, body)
						for i, part := range layout.parts {
							if i != 0 {
								src.WriteByte('+')
							}
							fmt.Fprintf(&src, "p%s*%d", part, 1<<(8*i))
						}
						src.WriteString("}\n")
						fmt.Fprintf(&main, "println(f%d(true),f%d(false))\n", id, id)
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
