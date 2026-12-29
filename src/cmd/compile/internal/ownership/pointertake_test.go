// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPointerTake(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"named index", `last:=len(s)-1;p:=s[last];s=s[:last];if *p==2&&len(s)==last{println("pass")}`},
		{"named loop", `sum:=0;for len(s)>0{last:=len(s)-1;p:=s[last];s=s[0:last];sum=sum*10+*p};if sum==21{println("pass")}`},
		{"consume", `p:=s[len(s)-1];s=s[:len(s)-1];add(p);if *p==3&&len(s)==1&&*s[0]==1{println("pass")}`},
		{"loop", `sum:=0;for len(s)>0{p:=s[len(s)-1];s=s[:len(s)-1];sum=sum*10+*p};if sum==21{println("pass")}`},
		{"reinsert", `p:=s[len(s)-1];s=s[:len(s)-1];add(p);s=append(s,p);if *s[1]==3{println("pass")}`},
		{"reuse", `p:=s[len(s)-1];s=s[:len(s)-1];s=append(s,cell(4));if *p==2&&*s[1]==4{println("pass")}`},
		{"transfer", `p:=s[len(s)-1];s=s[:len(s)-1];c:=make(chan *int,1);c<-p;q:=<-c;if *q==2{println("pass")}`},
		{"repeated", `a:=s[len(s)-1];s=s[:len(s)-1];b:=s[len(s)-1];s=s[:len(s)-1];if *a==2&&*b==1&&len(s)==0{println("pass")}`},
		{"last borrow", `q:=s[1];add(q);p:=s[len(s)-1];s=s[:len(s)-1];if *p==3{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPointerTakeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"wrong variable", `last:=len(s)-2;p:=s[last];s=s[:last];add(p)`},
		{"changed index", `last:=len(s)-1;last--;p:=s[last];s=s[:last];add(p)`},
		{"changed header", `last:=len(s)-1;s=append(s,cell(3));p:=s[last];s=s[:last];add(p)`},
		{"empty", `s=s[:0];p:=s[len(s)-1];s=s[:len(s)-1];add(p)`},
		{"wrong index", `p:=s[len(s)-2];s=s[:len(s)-1];add(p)`},
		{"wrong prefix", `p:=s[len(s)-1];s=s[:len(s)-2];add(p)`},
		{"late alias", `q:=s[1];p:=s[len(s)-1];s=s[:len(s)-1];both(q,p)`},
		{"late read", `q:=s[1];p:=s[len(s)-1];s=s[:len(s)-1];if *q==*p{println("bad")}`},
		{"late defer", `defer add(s[1]);p:=s[len(s)-1];s=s[:len(s)-1];add(p)`},
		{"range", `for range s{p:=s[len(s)-1];s=s[:len(s)-1];add(p)}`},
		{"double", `p:=s[len(s)-1];s=s[:len(s)-1];s=append(s,p);add(p)`},
		{"intervening", `p:=s[len(s)-1];add(s[1]);s=s[:len(s)-1];add(p)`},
		{"stale", `p:=s[len(s)-1];s=s[:len(s)-1];both(p,s[1])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", sliceLoanProgram+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
			}
		})
	}
}
