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

// Vary both subscripts independently, including equal indices in
// different fields. Weights distinguish which field and which element
// each store reached, including padding between the fields.
func TestStridedArrayAccess(t *testing.T) {
	var src, main strings.Builder
	src.WriteString("package main\ntype pair struct{a int; pad byte; b int}\nfunc set(x,y *int){*x+=37;*y+=41}\n")
	main.WriteString("func main(){\n")
	var cases []string
	for _, indices := range [][2]string{
		{"j", "k"},
		{"j*2", "1+2*k"},
		{"j<<1", "7-(k<<1)"},
		{"j*3", "2+3*k"},
		{"3*j", "10-3*k"},
		{"j*4", "k*2+1"},
	} {
		for _, order := range [][2]string{indices, {indices[1], indices[0]}} {
			for _, fields := range [][2]string{{"a", "b"}, {"b", "a"}, {"a", "a"}, {"b", "b"}} {
				if indices[0] == "j" && fields[0] == fields[1] {
					continue
				}
				for _, saved := range []bool{false, true} {
					x, y := order[0], order[1]
					prefix := "p:=new([16]pair);j,k:=i&3,(i>>2)&3;"
					if saved {
						prefix += "l,h:=" + x + "," + y + ";"
						x, y = "l", "h"
					}
					for _, form := range []string{
						"q:=p;p%[1]s=37;q%[2]s=41",
						"q,r:=p,p;q%[1]s=37;r%[2]s=q%[1]s+4",
						"a,b:=&p%[1]s,&p%[2]s;*a=37;*b=41",
						"set(&p%[1]s,&p%[2]s)",
						"q:=p;for range 2{p%[1]s+=37;q%[2]s+=41}",
					} {
						id := len(cases)
						body := prefix + fmt.Sprintf(form, "["+x+"]."+fields[0], "["+y+"]."+fields[1])
						cases = append(cases, body)
						fmt.Fprintf(&src, "//go:noinline\nfunc f%d(i int)int{%s;return 0", id, body)
						for i := range 16 {
							fmt.Fprintf(&src, "+p[%d].a*%d+p[%d].b*%d", i, 2*i+1, i, 2*i+2)
						}
						src.WriteString("}\n")
						main.WriteString("println(")
						for i := range 16 {
							if i != 0 {
								main.WriteByte(',')
							}
							fmt.Fprintf(&main, "f%d(%d)", id, i)
						}
						main.WriteString(")\n")
					}
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, src.String()+main.String(), cases)
}

// Generate only conflicting pairs. Determine the intersection by
// enumerating all sixteen input pairs, independently of the compiler.
func TestStridedArrayConflicts(t *testing.T) {
	var src strings.Builder
	src.WriteString("package writes\ntype pair struct{a int; pad byte; b int}\nfunc set(x,y *int){*x+=37;*y+=41}\n")
	first := strings.Count(src.String(), "\n") + 1
	var cases []string
	for a := 1; a <= 4; a++ {
		for b := 1; b <= 4; b++ {
			for x := range 4 {
				for y := range 4 {
					overlap := false
					for i := range 4 {
						for j := range 4 {
							if a*i+x == b*j+y {
								overlap = true
							}
						}
					}
					if !overlap {
						continue
					}
					for _, field := range []string{"", ".a", ".b"} {
						typ := "pair"
						if field == "" {
							typ = "int"
						}
						body := fmt.Sprintf("p:=new([16]%s);j,k:=i&3,(i>>2)&3;l,h:=%d*j+%d,%d*k+%d;set(&p[l]%s,&p[h]%s)", typ, a, x, b, y, field, field)
						fmt.Fprintf(&src, "func f%d(i int){%s}\n", len(cases), body)
						cases = append(cases, body)
					}
				}
			}
		}
	}
	checkOverlappingWrites(t, src.String(), first, cases)
}

// Field zero, padding and adjacent array elements exercise different
// offsets as T changes. Compare both orders for every pair of getters.
// For a repeated field, require the conflict at that exact call.
func TestForwardedFields(t *testing.T) {
	var good, bad, main strings.Builder
	good.WriteString("package main\n")
	bad.WriteString("package writes\n")
	parts := []string{"a", "b[0]", "b[1]", "c"}
	var decl strings.Builder
	decl.WriteString(`type score int64
type row[T any] struct { a T; pad byte; b [2]T; c T }
func set[T ~uint8|~int16|~int64](x,y *T){*x+=5;*y+=9}
`)
	for i, part := range parts {
		fmt.Fprintf(&decl, "func field%d[T any](r *row[T])*T{return &r.%s}\n", i, part)
		fmt.Fprintf(&decl, "func via%d[T any](r *row[T])*T{return field%d(r)}\n", i, i)
	}
	good.WriteString(decl.String())
	bad.WriteString(decl.String())
	first := strings.Count(bad.String(), "\n") + 1
	main.WriteString("func main(){\n")
	var accepted, rejected []string
	for _, typ := range []string{"byte", "int16", "int64", "score"} {
		start := "p:=new(row[" + typ + "]);p.a=1;p.b[0]=2;p.b[1]=3;p.c=4;"
		for i := range parts {
			for j := range parts {
				x, y := fmt.Sprintf("via%d(p)", i), fmt.Sprintf("field%d(p)", j)
				if i == j {
					for _, other := range []string{x, y, "&p." + parts[j]} {
						body := start + "set(" + x + "," + other + ")"
						fmt.Fprintf(&bad, "func f%d(){%s}\n", len(rejected), body)
						rejected = append(rejected, body)
					}
					continue
				}
				for _, form := range []string{
					"if flag{set(%[1]s,%[2]s)}else{set(%[2]s,%[1]s)}",
					"q:=%[1]s;r:=%[2]s;*q+=7;*r+=*q",
					"q:=%[1]s;if flag{q=%[2]s};*q+=11",
					"for range 3{q:=%[1]s;*q++;r:=%[2]s;*r+=2}",
				} {
					id := len(accepted)
					body := start + fmt.Sprintf(form, x, y)
					accepted = append(accepted, body)
					fmt.Fprintf(&good, "//go:noinline\nfunc f%d(flag bool)int{%s;return int(p.a)|int(p.b[0])<<8|int(p.b[1])<<16|int(p.c)<<24}\n", id, body)
					fmt.Fprintf(&main, "println(f%d(true),f%d(false))\n", id, id)
				}
			}
		}
	}
	main.WriteString("}\n")
	compareTraces(t, good.String()+main.String(), accepted)
	checkOverlappingWrites(t, bad.String(), first, rejected)
}

// Transpose the two selectors, including when they pick the same row.
// Check every column parity and both field orders. An equal parity and
// field has a concrete conflict at i=0. The other pairs must be disjoint.
func TestMatrixBorrows(t *testing.T) {
	const header = "type pair struct{a int; pad byte; b int}\nfunc set(x,y *int){*x=37;*y=41}\n"
	var good, bad, main strings.Builder
	good.WriteString("package main\n" + header)
	bad.WriteString("package writes\n" + header)
	first := strings.Count(bad.String(), "\n") + 1
	main.WriteString("func main(){\n")
	var cases, conflicts []string
	for _, rows := range []int{2, 4, 8} {
		for a := range 2 {
			for b := range 2 {
				for _, fields := range []string{"aa", "ab", "ba", "bb"} {
					body := fmt.Sprintf("p:=new([%d][8]pair);j,k:=i&3,(i>>2)&3;set(&p[j&%d][2*k+%d].%c,&p[k&%d][2*j+%d].%c)", rows, rows-1, a, fields[0], rows-1, b, fields[1])
					if a == b && fields[0] == fields[1] {
						fmt.Fprintf(&bad, "func f%d(i int){%s}\n", len(conflicts), body)
						conflicts = append(conflicts, body)
						continue
					}
					id := len(cases)
					cases = append(cases, body)
					fmt.Fprintf(&good, "func f%d(i int)int{%s;sum:=0;for r:=range %d{for c:=range 8{v:=p[r][c];sum+=(8*r+c+1)*(v.a+3*v.b)}};return sum}\n", id, body, rows)
					fmt.Fprintf(&main, "for i:=range 16{print(f%d(i),\" \")};println()\n", id)
				}
			}
		}
	}
	main.WriteString("}\n")
	checkOverlappingWrites(t, bad.String(), first, conflicts)
	compareTraces(t, good.String()+main.String(), cases)
}
