// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrderedViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", partitionConsumer)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func split(s []int, i, j, k, end int) {
 if i<0 || i>j || j>k || k>end || end>len(s){return}
 left:=s[:i:j]
 right:=s[k:end:end]
 leaf.Both(left,right)
}
func main(){
 for i:=range 6{for j:=range 6{for k:=range 6{for end:=range 6{
  s:=make([]int,4,8)
  split(s,i,j,k,end)
  for n,v:=range s{
   want:=0
   if i<=j&&j<=k&&k<=end&&end<=4{
    if n<i{want=2}else if n>=k&&n<end{want=3}
   }
   if v!=want{return}
  }
 }}}}
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// Excluding equality strengthens a known order on either branch.
// Test both operand orders including empty windows.
func TestStrictOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func window(s []int, i, j int) int {
 if i<0 || i>j || j>len(s) {return -1}
 if j==i{return -1}
 return s[i]
}
func first(s string) int {
 if 0!=len(s){return int(s[0])}
 return -1
}
func main(){
 s:=make([]int,2)
 s[1]=9
 println(window(s,1,2),window(s,2,2),first("a"),first(""))
}`)
	checkProfiles(t, dir, "9 -1 97 -1\n")
}

func TestOrderFlowReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"unordered unequal", "if i>=0 && i!=j && j<=len(s){_=s[i]}"},
		{"unknown sign", "if i!=0 && i<=len(s){_=s[:i]}"},
		{"replaced length", "if len(s)!=0{s=s[:0];_=s[0]}"},
		{"saved count", "for k:=range j {if k==0 {j=0;continue};if j<=len(s){_=s[k]}}"},
		{"changed index", "if j<=len(s){for k:=range j {k=len(s);_=s[k]}}"},
		{"empty range", "if j<=len(s){for k=range j{};_=s[k]}"},
		{"shortened header", "if j<=len(s){for k:=range j{s=s[:0];_=s[k]}}"},
		{"spare capacity", "if i>=0 && i<=k && k<j && j<=len(s){leaf.Both(s[:i:j],s[k:])}"},
		{"unrelated paths", "if i>=0 && i<=len(s) && j>=0 && j<=len(s) { if i<=k || k<=j {leaf.Both(s[:i:i],s[j:])} }"},
		{"negative", "if i<j && j<=len(s){_=s[i]}"},
		{"overflow", "if i>=0 && i+1<len(s){_=s[i+1]}"},
		{"underflow", "if i<=len(s) && i-1>=0{_=s[i-1]}"},
		{"stale counter", "if 0<=i && i<j && j<=len(s){i,j=j,i;_=s[i]}"},
		{"stale header", "if 0<=i && i<j && j<=len(s){s=s[:0];_=s[i]}"},
		{"backedge", "if i>=0 && i<j && j<=len(s){for i<j {_=s[i];i--}}"},
		{"closure", "if i>=0 && i<j && j<=len(s){f:=func(){i=j};f();_=s[i]}"},
		{"conversion", "if i>=0 && i<j && j<=len(s){_=s[int(int8(i))]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", partitionConsumer)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func f(s []int,i,j,k int){`+tc.body+`}
func main(){s:=make([]int,3);f(s,0,3,1);t:=make([]int,1);leaf.Both(s,t)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection, got %v %s", err, out)
			}
		})
	}
}

func TestSlicesCheckedSource(t *testing.T) {
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "genownership.go", "-check")
	cmd.Dir = filepath.Join(testenv.GOROOT(t), "src", "slices")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated slices package: %v %s", err, out)
	}
}

func TestOrderedSort(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("slices"; "sort")
type key int
type list []key
func main(){
 var empty []int
 sort.Ints(empty)
 var zero float64
 nan:=zero/zero
 floats:=[]float64{9,nan,8,-2,1,nan,0,5,4,-5,3,7,5,9,1,2}
 sort.Float64s(floats)
 if !slices.IsSorted(floats) || floats[0]==floats[0] || floats[1]==floats[1] || floats[2]!=-5 || floats[15]!=9{return}
 for n:=range 260{
  for mode:=range 6{
   var counts [260]int
   a:=make(list,n)
   for i:=range a {
    v:=0
    switch mode{
    case 0:v=i
    case 1:v=n-i
    case 2:v=(i*7919+n)%37
    case 3:v=i%2
    case 4:v=(i*i)%101
    }
    if v<0||v>=len(counts){return}
    counts[v]++
    a[i]=key(v-50)
   }
   slices.Sort(a)
   if !slices.IsSorted(a){return}
   for _,v:=range a{
    k:=int(v)+50
    if k<0 || k>=len(counts){return}
    counts[k]--
   }
   for _,n:=range counts{if n!=0{return}}
  }
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// An omitted bound is sound only while its guard dominates the load.
// Keep the indexed operand under the short circuit after substitution.
// An explicit noinline and an effectful call must both survive.
func TestScalarPredicates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func different[T ~int](a,b T)bool{return a!=b}
func before[T ~int](a,b T)bool{return different(a,b)&&a<b}
//go:noinline
func pinned[T ~int](a,b T)bool{return a>b}
func touch[T ~int](p *T)bool{*p++;return *p>0}
func scan[T ~int](x []T)int{
 i:=1
 for i<len(x) && before(x[i-1],x[i]){i++}
 var n T
 if i==len(x) && touch(&n) && pinned(n,0){return i}
 return -1
}
func main(){
 var empty []int
 println(scan(empty),scan([]int{1}),scan([]int{1,2,3}),scan([]int{1,1}))
}`)
	checkProfiles(t, dir, "-1 1 3 -1\n")
	for _, opt := range []bool{false, true} {
		flags := []string{"-ownership"}
		if !opt {
			flags = append(flags, "-gcflags=all=-l")
		}
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		syms, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", filepath.Join(dir, "app")).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"before", "different", "pinned", "touch"} {
			want := !opt || name == "pinned" || name == "touch"
			if strings.Contains(string(syms), " T main."+name+"[") != want {
				t.Errorf("optimized=%t: want %s retained=%t", opt, name, want)
			}
		}
	}
}

func TestQuotientWindows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pick(x []int) int {
 n:=len(x)
 if n<=0{return -1}
 n,a:=n/2,n/3
 if x[n]!=n || x[a]!=a{return -2}
 return n
}
func main(){
 for n:=range 100{
  s:=make([]int,n)
  for i:=range s{s[i]=i}
  k:=pick(s)
  if n==0 && k!=-1 || n!=0 && k!=n/2{return}
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// The guard ties an untrusted count to a specific slice. A successful
// integer range step must preserve the strict bound even without SSA.
func TestOrderFlowRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func sum(s []byte,n int)int{
 if n>len(s){return -1}
 total:=0
 for i:=range n {total+=int(s[i])}
 return total
}
func main(){
 p:=[]byte{10,20,12}
 println(sum(p,-1),sum(p,0),sum(p,2),sum(p,3),sum(p,4))
}`)
	checkProfiles(t, dir, "0 0 30 42 -1\n")
}
