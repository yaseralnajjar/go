// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerTruncation(t *testing.T) {
	for _, tc := range []struct{ name, loop, want string }{
		{"pop", "for len(s)!=0{n+=s[len(s)-1];s=s[:len(s)-1]}", "10"},
		{"pairs", "for len(s)>=2{n++;s=s[:len(s)-2]}", "2"},
		{"both arms", "for len(s)>0{n++;if n==2{s=s[:0]}else{s=s[:len(s)-1]}}", "2"},
		{"continue", "for len(s)>0{n++;if n==2{s=s[:0];continue};s=s[:len(s)-1]}", "2"},
		{"else continue", "for len(s)>0{n++;if n!=2{n+=0}else{s=s[:0];continue};s=s[:len(s)-1]}", "2"},
		{"early break", "for len(s)!=0{if n==3{break};n++;s=s[:len(s)-1]}", "3"},
		{"skipped", "for len(s)>0{if n>0{s=s[:len(s)-1]}}", ""},
		{"regrow", "for len(s)>0{s=s[:len(s)-1];s=append(s,1)}", ""},
		{"skip cut", "for len(s)!=0{if n==0{continue};s=s[:0]}", ""},
		{"labeled", "outer:for len(s)!=0{for range 2{if n==0{continue outer}};s=s[:0]}", ""},
		{"unchanged", "for len(s)!=0{s=s[:len(s)]}", "reject"},
		{"wrong step", "for len(s)>0{s=s[:len(s)-2]}", "reject"},
		{"other header", "var q []int;q=append(q,1);for len(s)>0{q=q[:0]}", ""},
		{"zero allowed", "for len(s)>=0{s=s[:0]}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(c chan int,n int){
 var s []int
 s=append(s,1,2,3,4)
 `+tc.loop+`
 c<-n
}
func main(){c:=make(chan int);go worker(c,0);println(<-c)}`)
			switch tc.want {
			case "reject":
				rejectProfiles(t, dir)
			case "":
				checkPolledHelper(t, dir)
			default:
				checkProfiles(t, dir, tc.want+"\n")
			}
		})
	}
}

func TestWorkerChainDrain(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		poll       bool
	}{
		{"drain", "p:=head;sum+=*p.value;head=head.next", false},
		{"branch", "if sum>0{head=nil}else{sum+=*head.value;head=head.next}", false},
		{"push", "head=&node{new(sum),head}", true},
		{"conditional pop", "if sum!=0{head=head.next}", true},
		{"continue", "if sum==0{continue};head=head.next", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type node struct {value *int;next *node}
func worker(c chan int){
 var head *node
 for i:=range 128{p:=new(i+1);head=&node{p,head}}
 sum:=0
 for head!=nil{`+tc.body+`}
 c<-sum
}
func main(){c:=make(chan int);go worker(c);println(<-c)}`)
			if tc.poll {
				checkPolledHelper(t, dir)
				return
			}
			want := "8256\n"
			if tc.name == "branch" {
				want = "128\n"
			}
			checkProfiles(t, dir, want)
		})
	}
}

func TestShortenedHeaderExit(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"return", "if b{s=s[:0];return 1};return s[0]", false},
		{"else return", "if b{return s[0]}else{s=s[:0];return 1}", false},
		{"switch", "switch b{case true:if b{s=s[:0];break}};return s[0]", true},
		{"nested break", "switch b{case true:if b{if b{s=s[:0];break};return 1}};return s[0]", true},
		{"loop break", "for len(s)>0{if b{s=s[:0];break};return s[0]};return s[0]", true},
		{"loop exit", "for len(s)>0{if b{s=s[:0];continue};return s[0]};return s[0]", true},
		{"else falls through", "if b{return 1}else{s=s[:0]};return s[0]", true},
		{"then falls through", "if b{s=s[:0]}else{return 1};return s[0]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(b bool)int{
 s:=make([]int,1)
 s[0]=1
 `+tc.body+`
}
func main(){println(run(false),run(true))}`)
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "1 1\n")
			}
		})
	}
}
