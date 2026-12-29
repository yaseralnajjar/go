// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// Test the frame and evaluation checks before the IR checker can reject
// the same program for a different reason.
func TestForwardingRangeRewrite(t *testing.T) {
	for _, tc := range []struct {
		name, decl, body string
		fuse             bool
	}{
		{"array", "var a [1]int", "println(i)", true},
		{"pointer", "var a *[1]int", "println(i)", false},
		{"recover", "var a [1]int", "println(i, recover())", false},
		{"other frame", "var a [1]int", "defer func(){println(recover())}();println(i)", true},
		{"shadow", "var a [1]int;recover:=func()int{return 1}", "println(i, recover())", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := `package p
func f(){
 ` + tc.decl + `
 for i,_:=range func(next func(int,int)bool){
  for k,v:=range a{if !next(k,v){return}}
 }{` + tc.body + `}
}`
			f, err := syntax.Parse(syntax.NewFileBase("p.go"), strings.NewReader(src), nil, nil, syntax.CheckBranches)
			if err != nil {
				t.Fatal(err)
			}
			files := []*syntax.File{f}
			info := &types2.Info{
				Defs:               make(map[*syntax.Name]types2.Object),
				Uses:               make(map[*syntax.Name]types2.Object),
				StoreTypesInSyntax: true,
			}
			var conf types2.Config
			if _, err := conf.Check("p", files, info); err != nil {
				t.Fatal(err)
			}
			body := f.DeclList[0].(*syntax.FuncDecl).Body.List
			clause := body[len(body)-1].(*syntax.ForStmt).Init.(*syntax.RangeClause)
			old := clause.X
			pw := pkgWriter{info: info}
			pw.lowerForwardingRanges(files)
			if got := clause.X != old; got != tc.fuse {
				t.Errorf("fused = %v, want %v", got, tc.fuse)
			}
		})
	}
}
