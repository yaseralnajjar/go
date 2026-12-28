// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_cycles uses packages of the standard library whose objects refer to each
// other in cycles. They stay behind, but the results must be right.
package main

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"text/template"

	"progs/live"
)

type person struct {
	Name    string
	Friends []*person
	Tags    map[string]string
}

func (p *person) Greet(s string) string { return s + " " + p.Name }

func newPerson(i int) *person {
	p := &person{Name: fmt.Sprint("p", i), Tags: map[string]string{"k": fmt.Sprint("v", i)}}
	for j := range 3 {
		p.Friends = append(p.Friends, &person{Name: fmt.Sprint("f", i, "-", j)})
	}
	return p
}

func round(i int) {
	if i%10 != 0 {
		return
	}
	p := newPerson(i)
	var buf bytes.Buffer
	live.Check(gob.NewEncoder(&buf).Encode(p) == nil, "gob.Encode")
	q := new(person)
	live.Check(gob.NewDecoder(&buf).Decode(q) == nil, "gob.Decode")
	live.Churn()
	live.Check(q.Name == p.Name && q.Friends[2].Name == p.Friends[2].Name && q.Tags["k"] == p.Tags["k"], "gob")

	t := template.Must(template.New("t").Funcs(template.FuncMap{"up": strings.ToUpper}).Parse(
		`{{define "f"}}<{{.Name | up}}>{{end}}{{.Greet "hi"}}{{range $i, $f := .Friends}}{{template "f" $f}}{{end}}{{with .Tags}}{{.k}}{{end}}`))
	var b strings.Builder
	live.Check(t.Execute(&b, p) == nil, "template")
	live.Churn()
	live.Check(b.String() == fmt.Sprintf("hi p%d<F%d-0><F%d-1><F%d-2>v%d", i, i, i, i, i), b.String())

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", "package x\nfunc f( a int)int{return a+"+fmt.Sprint(i)+"}\n", parser.ParseComments)
	live.Check(err == nil, "parser")
	n := 0
	ast.Inspect(f, func(ast.Node) bool { n++; return true })
	b.Reset()
	live.Check(format.Node(&b, fset, f) == nil && n > 10, "format")
	live.Churn()
	live.Check(b.String() == fmt.Sprintf("package x\n\nfunc f(a int) int { return a + %d }\n", i), b.String())
}

func main() { live.Open("rv_cycles", "cycles", round) }
