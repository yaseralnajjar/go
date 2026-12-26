// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestLocalCursor(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"copy", "p:=make([]byte,8);p[1]=42;v:=p;v=v[1:];note(v);note(p)", "7 42\n8 0\n"},
		{"array", "var p [8]byte;p[4]=37;v:=p[3:];v=v[1:];note(v)", "4 37\n"},
		{"bounded", "p:=make([]byte,8);p[1]=42;v:=p[:4:4];v=v[1:];pair(v,p[4:]);note(v)", "3 1\n"},
		{"descendant", "p:=make([]byte,8);p[2]=33;v:=p[:];v=v[1:];w:=v[:];if len(w)>0{w=w[1:]};note(w);note(v)", "6 33\n7 0\n"},
		{"retained", "var p []byte;p=append(p,1,2,3,4);v:=p[:];if len(v)>0{v=v[1:]};p=append(p,p...);note(v);note(p)", "3 2\n8 1\n"},
		{"restart", "p:=make([]byte,8);for range 2{v:=p[:];v=v[3:];note(v)}", "5 0\n5 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", cursorProgram+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

const cursorProgram = `package main
//go:noinline
func note(p []byte){if len(p)>0{println(len(p),p[0])}}
func pair(p,q []byte){if len(p)>0 && len(q)>0{p[0]=q[0]+1}}
func main(){`

func TestLocalCursorReject(t *testing.T) {
	for name, body := range map[string]string{
		"overlap":      "v=v[1:];if len(v)>0{pair(v[:1:1],p[1:2:2])}",
		"descendant":   "v=v[1:];w:=v[:];if len(w)>0{pair(w[:1:1],p[1:2:2])}",
		"old length":   "n:=len(v);v=v[n:];println(v[0])",
		"old capacity": "for range 2{note(v[:8]);if len(v)>0{v=v[1:]}}",
		"old index":    "for i:=range v{if len(v)>0{v=v[1:]};println(v[i])}",
		"short":        "v=v[5:];v=v[4:];note(v)",
		"overflow":     "n:=len(v);v=v[n+1:];note(v)",
		"rebase":       "v=v[1:];v=append(v,9);note(v)",
		"replace":      "q:=make([]byte,2);v=v[1:];v=q;note(v)",
		"tuple":        "q:=make([]byte,2);v=v[1:];v,q=q,v;note(v)",
		"conditional":  "if len(p)>0{v=v[1:]};v=v[8:];note(v)",
	} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", cursorProgram+"p:=make([]byte,8);v:=p[:];"+body+"}")
			rejectProfiles(t, dir)
		})
	}
}
