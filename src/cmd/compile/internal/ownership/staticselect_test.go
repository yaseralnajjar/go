// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const selectFactory = `package main
func cell(n int)*int{p:=new(int);*p=n;return p}
func visit(n *int,digit int,p *int)*int{*n=*n*10+digit;return p}
`

func TestPrivateSends(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func choose(take bool){
	var before,after chan *int
	c:=make(chan *int,2)
	p:=cell(9)
	n:=0
	select{
	case before<-visit(&n,1,p):println("bad")
	case c<-visit(&n,2,cell(8)):
		if n!=123 || *p!=9 {println("bad")}
		if take && *<-c==8 {println("selected")}
	case after<-visit(&n,3,cell(7)):println("bad")
	default:println("bad")
	}
	if *p!=9 {println("bad")}
}
func skip(){
	p:=cell(7)
	var a,b chan *int
	n:=0
	select{
	case a<-visit(&n,1,p):
	default:if n==12 && *p==7{println("default")}
	case b<-visit(&n,2,cell(6)):
	}
}
func main(){choose(true);choose(false);skip()}`)
	checkProfiles(t, dir, "selected\ndefault\n")
}

func TestPrivateSendReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"competing", "a:=make(chan *int,1);b:=make(chan *int,1);select{case a<-cell(1):case b<-cell(2):}"},
		{"moved", "var d chan *int;c:=make(chan *int,1);p:=cell(1);select{case c<-p:case d<-cell(2):};_=*p"},
		{"moved loser", "var d chan *int;c:=make(chan *int,1);n:=0;p:=cell(1);q:=make(chan *int,1);q<-p;select{case c<-cell(2):case d<-visit(&n,1,p):}"},
		{"full", "var d chan *int;c:=make(chan *int,1);p:=cell(1);c<-p;select{case c<-cell(2):case d<-cell(3):default:}"},
		{"changed", "var d chan *int;c:=make(chan *int,1);d=c;select{case c<-cell(1):case d<-cell(2):}"},
		{"repeat", "var d chan *int;c:=make(chan *int,1);select{case c<-cell(1):for range 2{_=*<-c};case d<-cell(2):}"},
		{"observer", "var d chan *int;c:=make(chan *int,1);select{case c<-cell(1):_=*<-c;case d<-cell(2):};_=len(c)"},
		{"blocked", "var d chan *int;select{case d<-cell(1):}"},
		{"capture", "var d chan *int;c:=make(chan *int,1);defer func(){_=len(d)}();select{case c<-cell(1):case d<-cell(2):}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", selectFactory+"func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected checked rejection: %v %s", err, out)
			}
		})
	}
}
