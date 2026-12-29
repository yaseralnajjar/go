// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestGuardedLoans(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"complement", "q:=a;if flag{q=b};if !flag{*b+=2}else{*a+=2};*q++", "24 33"},
		{"two loans", "var q,r *int;if flag{q=b}else{q=a};if flag{r=a}else{r=b};*q++;*r++", "23 23"},
		{"new generation", "q:=a;if flag{q=b};if flag{a=cell(5)}else{b=cell(6)};*q++", "26 53"},
		{"outer binding", "left:=k<2;q:=a;if left{q=b};if left==false{*b+=2}else{*a+=2};*q++", "24 33"},
		{"integer order", "q:=a;if k<2{q=b};if 2<=k{*b+=2}else{*a+=2};*q++", "24 33"},
		{"equality", "q:=a;if 1==k{q=b};if k!=1{*b+=2}else{*a+=2};*q++", "24 33"},
		{"backedge", "q:=a;if flag{q=b};for range 3{if flag{*a++}else{*b++};*q++}", "45 45"},
		{"short circuit", "var q *int;if flag{q=b}else if k>2{q=a};if flag||k>2{*q++}", "22 13"},
		{"fields", "type pair struct{x,y int};x:=new(pair);y:=new(pair);q:=x;if flag{q=y};if !flag{y.x++}else{x.x++};q.x++;*a=x.x;*b=y.x", "11 11"},
		{"slices", "x:=make([]int,4);y:=make([]int,4);var q []int;if flag{q=x}else{q=y};if flag{y[0]++}else{x[0]++};q[0]++;*a=x[0];*b=y[0]", "11 11"},
		{"projection", "x:=make([]int,2);y:=make([]int,5);var q []int;if flag{q=x}else{q=y};if flag{q[1]=2}else{q[4]=3};*a=x[1];*b=y[4]", "3 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func run(flag bool,k int)int{a:=cell(1);b:=cell(2);"+tc.body+";return 10**a+*b}\nfunc main(){println(run(false,3),run(true,1))}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestGuardedLoanReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"overlap", "q:=a;if flag{q=b};if flag{*b++}else{*a++};*q++"},
		{"different binding", "q:=a;if flag{q=b};if other{*a++}else{*b++};*q++"},
		{"shadowed", "q:=a;if flag{q=b};if flag:=other;flag{*a++}else{*b++};*q++"},
		{"reassigned", "q:=a;if flag{q=b};flag=!flag;if flag{*a++}else{*b++};*q++"},
		{"parallel store", "q:=a;if flag{q=b};flag,other=other,flag;if flag{*a++}else{*b++};*q++"},
		{"indirect store", "q:=a;if flag{q=b};p:=&flag;*p=other;if flag{*a++}else{*b++};*q++"},
		{"changed threshold", "q:=a;if k<2{q=b};if 3<=k{*b++}else{*a++};*q++"},
		{"different type", "q:=a;if k<2{q=b};if 2<=uint8(k){*b++}else{*a++};*q++"},
		{"loop binding", "q:=a;for i:=range 2{pick:=i==0;if pick{q=b};if !pick{*b++};*q++}"},
		{"short circuit", "var q *int;if flag{q=b}else if k>2{q=a};if flag||k>=2{*q++}"},
		{"stale bounds", "x:=make([]int,2);y:=make([]int,5);var q []int;if flag{q=x}else{q=y};if flag{q[4]=2}else{q[1]=3}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", loanHelpers+"func run(flag,other bool,k int){a:=cell(1);b:=cell(2);"+tc.body+";println(*a,*b)}\nfunc main(){run(true,false,2)}")
			rejectProfiles(t, dir)
		})
	}
}

// The two selections depend on the same parameter across the loop.
// Specialization and the lowered audit must preserve the binding.
func TestGuardedBufferPair(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/pair.go", `package leaf
func Histogram(p []byte, wide bool) (int, int) {
 a:=make([]int,4)
 b:=make([]int,4)
 var frequency,width []int
 if wide {width=a} else {width=b}
 if wide {frequency=b} else {frequency=a}
 for _,v:=range p {
  k:=int(v&3)
  frequency[k]++
  width[k]+=k+1
 }
 return frequency[0]+frequency[1]+frequency[2]+frequency[3],width[0]+width[1]+width[2]+width[3]
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=[]byte{4,1,2,3,7}
 n,w:=leaf.Histogram(p,false)
 x,y:=leaf.Histogram(p,true)
 if x==5&&n==5&&w==14&&y==14{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
