// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

const chainAliasProgram = `package main
type Node struct{v int; next *Node}
func run(flag bool)int{
    var h *Node
    for i:=range 4{h=&Node{i+1,h}}
    sum:=0
`

func TestChainAlias(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"payload", `p:=h;if p!=nil{p.v++;sum=h.v;h.v++;sum+=p.v;h=h.next}`, 11},
		{"repeat", `for h!=nil{p:=h;q:=p;sum+=q.v;h=h.next}`, 10},
		{"join", `p:=h;if p!=nil{if flag{sum=p.v;h=h.next}else{q:=p;sum=q.v;h=nil}}`, 4},
		{"fallthrough", `p:=h;if p!=nil{switch flag{case true:sum=p.v;fallthrough;default:sum+=p.v};h=h.next}`, 4},
		{"condition", `p:=h;if p!=nil && p.v>0{h=h.next;if h!=nil{sum=h.v}}`, 3},
		{"cursor", `for p:=h;p!=nil;p=p.next{q:=p;r:=q;sum+=r.v}`, 10},
		{"cursor update", `for p:=h;p!=nil;p=p.next{q:=p;q.v++;sum+=p.v}`, 14},
		{"reborrow cursor", `p:=h;for q:=p;q!=nil;q=q.next{r:=q;sum+=r.v};h=nil`, 10},
		{"literal", `a:=&Node{4,nil};p:=a;if p!=nil{sum=p.v}`, 4},
		{"traverse", `p:=h;for q:=p;q!=nil;q=q.next{sum+=q.v};h=nil`, 10},
		{"push", `p:=h;if p!=nil{h=&Node{p.v+1,p}};if h!=nil{sum=h.v}`, 5},
		{"init", `if p:=h;p!=nil{sum=p.v;h=h.next}`, 4},
		{"branch", `p:=h;if flag{h=nil;return 4};if p!=nil{sum=p.v;h=h.next}`, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", chainAliasProgram+tc.body+`
    return sum
}
func main(){println(run(false),run(true))}
`)
			other := tc.want
			if tc.name == "fallthrough" {
				other *= 2
			}
			checkProfiles(t, dir, fmt.Sprintf("%d %d\n", tc.want, other))
		})
	}
}

func TestChainAliasReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"reset", `p:=h;h=nil;if p!=nil{sum=p.v}`},
		{"push", `p:=h;h=&Node{5,h};if p!=nil{sum=p.v}`},
		{"conditional pop", `p:=h;if flag && h!=nil{h=h.next};if p!=nil{sum=p.v}`},
		{"backedge", `p:=h;for h!=nil{if p!=nil{sum+=p.v};h=h.next}`},
		{"continue", `p:=h;for h!=nil{if flag{h=h.next;continue};if p!=nil{sum=p.v};break}`},
		{"fallthrough", `p:=h;switch flag{case true:h=nil;fallthrough;default:if p!=nil{sum=p.v}}`},
		{"transitive", `p:=h;q:=p;h=nil;if q!=nil{sum=q.v}`},
		{"stale source", `p:=h;h=nil;q:=p;if q!=nil{sum=q.v}`},
		{"replace", `p:=h;h=&Node{5,nil};if p!=nil{sum=p.v}`},
		{"capture", `p:=h;defer func(){if p!=nil{println(p.v)}}();h=nil`},
		{"reassigned", `p:=h;if flag{p=nil};if p!=nil{sum=p.v}`},
		{"link", `p:=h;if p!=nil{p.next=h}`},
		{"address", `p:=h;if p!=nil{v:=&p.v;sum=*v}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", chainAliasProgram+tc.body+`
    return sum
}
func main(){println(run(false))}
`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSiblingLengths(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"chain", `var h *Node
            for i:=range 4{h=&Node{i+1,h}}
            if h!=nil{if flag{h=h.next}else{sum=h.v;h=nil}}`, false},
		{"slice", `s:=make([]int,1);s[0]=4
            if flag{s=s[:0]}else{sum=s[0];s=s[:0]}`, false},
		{"nested", `s:=make([]int,1);s[0]=4
            if flag{if len(s)>0{s=s[:0]}}else{sum=s[len(s)-1]}`, false},
		{"pointers", `var s []*int;s=append(s,new(4))
            if len(s)>0{if flag{s=s[:0]}else{sum=*s[0];s=s[:0]}}`, false},
		{"joined", `s:=make([]int,1);s[0]=4
            if flag{s=s[:0]}else{sum=s[0]};sum+=s[0]`, true},
		{"other", `s:=make([]int,1);s[0]=4
            if flag{sum=s[0]}else{s=s[:0]};sum+=s[0]`, true},
		{"loop", `s:=make([]int,1)
            for i:=range 2{if i==0{s=s[:0]}else{sum=s[0]}}`, true},
		{"empty pointer", `var s []*int;s=append(s,new(4))
            if len(s)>0{if flag{s=s[:0]}else{sum=*s[0]};sum+=*s[0]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Node struct{v int; next *Node}
func run(flag bool)int{
    sum:=0
    `+tc.body+`
    return sum
}
func main(){println(run(false),run(true))}
`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "4 0\n")
			}
		})
	}
}
