// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const elementSearch = `package leaf

type Row struct { Key, Value int }

func Search(key int, a []Row) *Row {
	for i := range a {
		row := &a[i]
		if row.Key == key {
			return row
		}
	}
	return nil
}

func First(a []Row) *Row {
	if len(a) == 0 { return nil }
	return &a[0]
}

func Read(row *Row) int { return row.Value }
`

const elementClient = `package main
import "example.org/check/leaf"
func main() {
	a := make([]leaf.Row, 2)
	a[0].Key = 1
	a[0].Value = 17
	a[1].Key = 2
	a[1].Value = 42
`

func TestElementLookup(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"early return", `p:=leaf.Search(2,a);if p==nil{return};println(p.Value)`, "42\n"},
		{"short circuit", `p:=leaf.Search(2,a);if nil!=p && p.Value==42 {println(leaf.Read(p))}`, "42\n"},
		{"successive", `p:=leaf.Search(2,a);if p!=nil {p.Value++};a[0].Key=4
		q:=leaf.Search(4,a);if q!=nil {println(q.Value)}`, "17\n"},
		{"search", `for key:=range 3 {
			if p:=leaf.Search(key,a);p!=nil{println(leaf.Read(p))}else{println(-1)}
		}`, "-1\n17\n42\n"},
		{"direct", `if p:=leaf.First(a);p!=nil{println(p.Value)}`, "17\n"},
		{"last use", `if p:=leaf.Search(1,a);p!=nil{println(p.Value);a[0].Value=32}
		if p:=leaf.Search(1,a);p!=nil{println(leaf.Read(p))}`, "17\n32\n"},
		{"exclusive", `if p:=leaf.Search(2,a);p!=nil{p.Value++}
		println(a[1].Value)`, "43\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", elementSearch)
			write(t, dir, "main.go", elementClient+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestElementLookupReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"mutation", "a[0].Value=1;println(p.Value)"},
		{"growth", "a=append(a,a[0]);println(p.Value)"},
		{"copy", "copy(a,a[1:]);println(p.Value)"},
		{"fallback", "println(p.Value)}else{println(p.Value)"},
		{"rebind", "p=new(leaf.Row);println(p.Value)"},
		{"capture", "go func(){println(p.Value)}()"},
		{"escape", "result=p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", elementSearch)
			body := "if p:=leaf.Search(2,a);p!=nil{" + tc.body + "}"
			if tc.name == "escape" {
				body = "var result *leaf.Row;" + body + ";_=result"
			}
			write(t, dir, "main.go", elementClient+body+"}")
			rejectProfiles(t, dir)
		})
	}
	for _, tc := range []struct{ name, stmt string }{
		{"other source", "b:=make([]Row,1);return &b[0]"},
		{"mixed fresh", "return new(Row)"},
		{"return stack", "var x Row;return &x"},
		{"reassigned header", "a=make([]Row,1);return &a[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", strings.Replace(elementSearch, "return row", tc.stmt, 1))
			write(t, dir, "main.go", elementClient+"if p:=leaf.Search(2,a);p!=nil{println(p.Value)}}")
			rejectProfiles(t, dir)
		})
	}
}

func TestElementPresenceReject(t *testing.T) {
	for _, expr := range []string{
		"println(p.Value)",
		"println(leaf.Read(p))",
		"if p==nil || p.Value==42 { println(p.Value) }",
		"if p!=nil {println(p.Value)};println(p.Value)",
		"if p==nil {println(1)};if a[0].Key>0 {println(leaf.Read(p))}",
		"if p!=nil {a=append(a,a[0]);println(leaf.Read(p))}",
	} {
		t.Run(expr, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", elementSearch)
			write(t, dir, "main.go", elementClient+"p:=leaf.Search(3,a);"+expr+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestElementLookupScalar(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"update", "if p != nil { *p = 42 };println(a[0])"},
		{"unguarded", "println(*p)"},
		{"wrong arm", "if p == nil { println(*p) }"},
		{"backedge", "if p != nil { for range 2 { println(*p); a[0]++ } }"},
		{"double loan", "q:=first(a);if p!=nil && q!=nil { *p=1;println(*q) }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func first(a []int) *int {
	if len(a)==0 {return nil}
	return &a[0]
}
func main(){
	a:=make([]int, 1)
	p:=first(a)
`+tc.body+"}")
			if tc.name == "update" {
				checkProfiles(t, dir, "42\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}
