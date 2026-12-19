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

// Compare masks, shifts and offsets in both directions. The low and
// high groups are disjoint for every input. Use the same expressions
// directly and through locals, including inside a pointer binding.
func TestArrayLoanRanges(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\nfunc set(x,y *int){*x+=11;*y+=29}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, mask := range []int{1, 3, 7} {
		for shift := 0; shift <= 2; shift++ {
			low := fmt.Sprintf("(i&%d)>>%d", mask, shift)
			for _, start := range []int{(mask >> shift) + 1, 15 - (mask >> shift)} {
				high := fmt.Sprintf("%d+((i&%d)>>%d)", start, mask, shift)
				for _, pair := range [][2]string{{low, high}, {high, low}} {
					for _, named := range []bool{false, true} {
						x, y := pair[0], pair[1]
						init := "p:=new([16]int);"
						if named {
							init += "l,h:=" + x + "," + y + ";"
							x, y = "l", "h"
						}
						for _, form := range []string{
							"q:=p;p[%[1]s]=11;q[%[2]s]=29",
							"q:=p;p[%[1]s]=11;r:=q;r[%[2]s]=p[%[1]s]+18",
							"a,b:=p,p;a[%[1]s]=11;b[%[2]s]=29",
							"a:=&p[%[1]s];b:=&p[%[2]s];*a=11;*b=29",
							"a,b:=&p[%[1]s],&p[%[2]s];*a=11;*b=29",
							"q,r:=p,p;a,b:=&q[%[1]s],&r[%[2]s];*a=11;*b=29",
							"q:=p;p[%[1]s]=11;b:=&q[%[2]s];*b=29",
							"set(&p[%[1]s],&p[%[2]s])",
							"q:=p;for range 3{p[%[1]s]+=11;q[%[2]s]+=29}",
							"q:=p;if i<0{p[%[1]s]=11;q[%[2]s]=29}else{p[%[2]s]=11;q[%[1]s]=29}",
						} {
							id := len(cases)
							body := init + fmt.Sprintf(form, x, y)
							cases = append(cases, body)
							fmt.Fprintf(&src, "//go:noinline\nfunc f%d(i int)int{%s;return ", id, body)
							for j := range 16 {
								if j > 0 {
									src.WriteByte('+')
								}
								fmt.Fprintf(&src, "p[%d]*%d", j, j+1)
							}
							src.WriteString("}\n")
							fmt.Fprintf(&main, "println(f%[1]d(0),f%[1]d(7),f%[1]d(-1),f%[1]d(-6))\n", id)
						}
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// Each row visits the entire key interval, including the last key.
// Mix adjacent and separated ranges and reverse one traversal. Compare
// all sixteen cells, since the total alone cannot detect a misplaced store.
func TestArrayLoanRangeKeys(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\nfunc set(x,y *int){*x+=11;*y+=29}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, n := range []int{1, 2, 3, 7, 8} {
		for _, count := range []string{fmt.Sprint(n), fmt.Sprintf("int8(%d)", n), fmt.Sprintf("uint8(%d)", n), fmt.Sprintf("[%d]int{}", n)} {
			for _, high := range []string{fmt.Sprintf("%d+i", n), fmt.Sprintf("i+%d", 16-n), fmt.Sprintf("%d-i", 2*n-1), "15-i"} {
				for _, pair := range [][2]string{{"i", high}, {high, "i"}} {
					for _, form := range []string{
						"p[%[1]s]+=11;q[%[2]s]+=29",
						"x,y:=%[1]s,%[2]s;p[x]+=11;q[y]+=p[x]+18",
						"a,b:=&p[%[1]s],&p[%[2]s];*a+=11;*b+=29",
						"set(&p[%[1]s],&p[%[2]s])",
						"p[%[1]s]++;if i==0{continue};q[%[2]s]+=29",
					} {
						id := len(cases)
						body := "p:=new([16]int);"
						if strings.Contains(form, "q[") {
							body += "q:=p;"
						}
						body += "for i:=range " + count + "{" + fmt.Sprintf(form, pair[0], pair[1]) + "}"
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(){%s;println(p[0]", id, body)
						for i := 1; i < 16; i++ {
							fmt.Fprintf(&src, ",p[%d]", i)
						}
						src.WriteString(")}\n")
						fmt.Fprintf(&main, "f%d()\n", id)
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// The order of the first uses of two indices cannot affect disjointness.
// Weight the two writes by position. Their coprime values (11 and
// 29) distinguish every ordered pair among the sixteen cells.
func TestComposedArrayIndices(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\nfunc set(x,y *int){*x+=11;*y+=29}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, key := range []string{
		"i&3",
		"(i&15)>>2",
		"uint8(i)%4",
		"(i&15)/4",
		"int8(i&3)",
		"uint64(i&3)",
		"(i&1)+((i>>1)&1)",
	} {
		for _, expr := range [][2]string{
			{"k", "k+4"},
			{"k", "7-k"},
			{"2*k", "8+2*k"},
			{"k<<1", "8+(k<<1)"},
			{"k+4", "k+12"},
			{"k", "(k+12)-4"},
		} {
			for _, pair := range [][2]string{expr, {expr[1], expr[0]}} {
				for _, decl := range []string{"", "l,h:=%[1]s,%[2]s;", "a:=%[1]s;b:=%[2]s;l,h:=a,b;"} {
					x, y := pair[0], pair[1]
					prefix := "p:=new([16]int);k:=" + key + ";"
					if decl != "" {
						prefix += fmt.Sprintf(decl, x, y)
						x, y = "l", "h"
					}
					for _, form := range []string{
						"q:=p;p[%[1]s]=11;q[%[2]s]=29",
						"q,r:=p,p;q[%[1]s]=11;r[%[2]s]=q[%[1]s]+18",
						"left,right:=&p[%[1]s],&p[%[2]s];*left=11;*right=29",
						"set(&p[%[1]s],&p[%[2]s])",
						"q:=p;for range 3{p[%[1]s]+=11;q[%[2]s]+=29}",
					} {
						id := len(cases)
						body := prefix + fmt.Sprintf(form, x, y)
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(i int)int{%s;return p[0]", id, body)
						for i := 1; i < 16; i++ {
							fmt.Fprintf(&src, "+p[%d]*%d", i, i+1)
						}
						src.WriteString("}\n")
						fmt.Fprintf(&main, "println(f%[1]d(0),f%[1]d(1),f%[1]d(7),f%[1]d(-1),f%[1]d(-2))\n", id)
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}
