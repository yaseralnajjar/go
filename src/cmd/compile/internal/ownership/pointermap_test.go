// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPointerTable(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Name string
type Dict map[Name]*int
func run(n int,s string)bool{
	m:=make(map[int]*int)
	for i:=range n {m[i]=cell(i)}
	for i:=range n {
		if p,ok:=m[i];ok {if *p!=i{return false}}else{return false}
		if i%2==0 {delete(m,i);delete(m,i)}
	}
	if len(m)!=n/2{return false}
	for i:=range n {
		if p:=m[i];p!=nil {if i%2==0 || *p!=i{return false}}else if i%2!=0{return false}
		p:=new(int);*p=i+1
		m[i]=p
	}
	for i:=range n {if p:=m[i];p!=nil {if *p!=i+1{return false}}else{return false}}
	clear(m)
	if len(m)!=0{return false}
	a:=make(Dict)
	k:=Name(s)
	a[k]=cell(1)
	a[""]=cell(3)
	a["abc"]=cell(2)
	if len(a)!=2{return false}
	if v,ok:=a[k];ok {if *v!=2{return false}}else{return false}
	delete(a,k)
	if v:=a[k];v!=nil{return false}
	b:=make(map[bool]*int)
	active:=len(a)==1
	b[active]=cell(4)
	b[false]=new(int)
	if v,ok:=b[true];ok{return *v==4}
	return false
}
func main(){if run(2048,"abc"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerTableLastUse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func update(k int) int {
	m:=make(map[int]*int)
	m[k]=cell(10)
	sum:=0
	if p,ok:=m[k];ok && *p==10 {
		if k==0 {
			delete(m,k)
			return len(m)
		}
		switch k {
		case 1:
			*p+=len(m)
			sum=*p
			clear(m)
		case 2:
			sum=*p
			fallthrough
		case 3:
			m[k]=cell(100)
		default:
			for i:=range 3 {
				*p+=i
				if i==2 {
					sum=*p
					delete(m,k)
					break
				}
			}
		}
	}
	if p:=m[k];p==nil {return sum} else {sum+=*p}
	return sum
}
func main(){for i:=range 5 {println(update(i))}}`)
	checkProfiles(t, dir, "0\n11\n110\n100\n13\n")
}

// The initializer and the following guard can share a scope even
// when unrelated operations follow. Keep each statement in source
// order and allow a new borrow after the previous guard has ended.
func TestPointerTableGuardScope(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func probe(k int){
 m:=make(map[int]*int)
 m[k]=cell(10)
 p,ok:=m[k]
 if ok && *p>0 {*p+=2}
 q:=m[k]
 if nil!=q{println(*q)}
 delete(m,k)
 v,found:=m[k]
 if !found {println("missing")} else {println(*v)}
 m[k]=cell(7)
 w:=m[k]
 if w==nil{return}
 sum:=*w
 for i:=range 3{
  v,found:=m[k+i]
  if found{sum+=*v}
  m[k+i+1]=cell(i)
 }
 switch k{
 case 1:
  a:=m[k]
  if a!=nil{sum+=*a}
  fallthrough
 default:
  z,ok:=m[k+3]
  if !ok || *z<0{return}
  sum+=*z
 }
 clear(m)
 println(sum,len(m))
}
func main(){probe(1);probe(3)}`)
	checkProfiles(t, dir, "12\nmissing\n24 0\n12\nmissing\n17 0\n")
}

func TestPointerTableAdjacentGuards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func run(k int) {
 m:=make(map[int]*int)
 m[k]=cell(1)
 a,ok:=m[k]
 if !ok{return}
 b:=*a
 p,has:=m[k]
 if has{*p+=b}
 q:=m[k]
 if q!=nil{b+=*q}
 r,valid:=m[k]
 if !valid{return}
 s:=*r
 delete(m,k)
 println(b,s)
}
func main(){run(0)}`)
	checkProfiles(t, dir, "3 2\n")
}

// Evaluate the key before the intervening writes. The entry remains
// unavailable until the first test of its value or status succeeds.
func TestPointerTableDelayedGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func probe(k int){
 m:=make(map[int]*int)
 m[1]=cell(9)
 m[2]=cell(37)
 p,ok:=m[k]
 k=2
 if ok && *p>0 {println(*p,k)}else{println("miss")}
 q:=m[2]
 n:=len(m)
 if nil!=q{println(*q,n)}
 a:=m[k]
 b:=cell(6)
 if a==nil{return}
 println(*a+*b)
 clear(m)
}
func main(){probe(1);probe(0)}`)
	checkProfiles(t, dir, "9 2\n37 2\n43\nmiss\n37 2\n43\n")
}

func TestPointerTablePending(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
 m:=make(map[int]*int)
 n:=make(map[int]*int)
 m[1]=cell(9)
 n[2]=cell(7)
 p,ok:=m[1]
 q,found:=n[2]
 k:=1
 {ok:=false;if ok{k++}}
 if found{println(*q,k)}
 if ok{println(*p)}
 for i:=range 3{
  v,hit:=m[i]
  count:=len(m)
  if !hit || *v==0{continue}
  println(*v,count)
  delete(m,i)
 }
 println(len(m))
}`)
	checkProfiles(t, dir, "7 1\n9\n9 1\n0\n")
}

func TestPointerTableEarlyExit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func tally(n int)int {
	m:=make(map[int]*int)
	for i:=range n {m[i]=cell(i)}
	sum:=0
	for i:=range n+3 {
		p,ok:=m[i]
		if !ok || *p==0 {continue}
		sum+=*p
		delete(m,i)
	}
	p:=m[0]
	if p==nil{return -1}
	*p+=1
	q,ok:=m[1]
	if !ok {return sum+len(m)}
	return *q
}
func main(){println(tally(0),tally(4),tally(200))}`)
	checkProfiles(t, dir, "-1 7 19901\n")
}

func TestPointerTableCommit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func update(n int) int {
	m:=make(map[int]*int)
	m[0]=cell(0)
	for i:=range n {
		p,ok:=m[0]
		if !ok {return -1}
		m[*p-i]=cell(*p+1)
	}
	if p:=m[0];p!=nil {
		sum:=*p
		delete(m,*p-n)
		return sum+len(m)
	}
	return -1
}
func main(){println(update(0),update(1),update(65536))}`)
	checkProfiles(t, dir, "0 1 65536\n")
}

// Every argument position needs a checked binding, including duplicate
// reads and the receiver. A helper may write through an exclusive loan.
func TestPointerTableCall(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Value(p *int)int{return *p}
func Sum(p,q *int)int{return Value(p)+Value(q)}
func Add(p *int,n int){*p+=n}
type Pair struct{X,Y int}
func (p *Pair) Scale(n int){p.X*=n;p.Y*=n}
func (p *Pair) Total()int{return p.X+p.Y}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func cell(i int)*int{return new(i)}
func add(p *int){leaf.Add(p,1)}
func read(*int){}
func main(){
 m:=make(map[int]*int)
 m[1]=cell(12)
 m[2]=cell(18)
 for i:=range 3{
  v,ok:=m[i]
  n:=len(m)
  if ok && leaf.Value(v)>0{f:=read;f(v);add(v);leaf.Add(v,n);println(leaf.Sum(v,v))}
 }
 sum:=0
 for _,v:=range m{add(v);sum+=leaf.Value(v)}
 println(sum)
 if v:=m[1];v!=nil{m[1]=cell(leaf.Value(v)+1)}
 if v:=m[1];v!=nil{println(leaf.Value(v));delete(m,1)}
 pairs:=make(map[int]*leaf.Pair)
 pairs[1]=new(leaf.Pair)
 if p,ok:=pairs[1];ok{p.X=3;p.Y=4;p.Scale(6);println(p.Total())}
}`)
	checkProfiles(t, dir, "30\n42\n38\n17\n42\n")
}

func TestPointerTableCallReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"multiple arguments", "if v,ok:=m[k];ok{leaf.Set(v,v)}"},
		{"forwarded write", "if v:=m[k];v!=nil{pass(v,v)}"},
		{"write in range", "for _,v:=range m{leaf.Set(v,v)}"},
		{"returned loan", "if v:=m[k];v!=nil{q:=leaf.Keep(v);println(*q)}"},
		{"returned in range", "for _,v:=range m{q:=leaf.Keep(v);println(*q)}"},
		{"retained key", "t:=make(map[*int]int);if v:=m[k];v!=nil{leaf.Save(t,v)};clear(m);println(len(t))"},
		{"forwarded key", "t:=make(map[*int]int);for _,v:=range m{save(t,v)};clear(m);println(len(t))"},
		{"gap", "p,ok:=m[k];leaf.Value(p);if ok{println(*p)}"},
		{"condition", "if v,ok:=m[k];ok || leaf.Value(v)>0{}"},
		{"call after delete", "if v:=m[k];v!=nil{delete(m,k);println(leaf.Value(v))}"},
		{"call across replacement", "if v,ok:=m[k];ok{for range 2{m[k]=cell(leaf.Value(v))}}"},
		{"late argument", "if v,ok:=m[k];ok{if k>0{clear(m)};println(leaf.Value(v))}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Value(p *int)int{return *p}
func Set(p,q *int){*p=*q}
func Save(t map[*int]int,p *int){t[p]=1}
func Keep(p *int)*int{return p}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func cell(i int)*int{return new(i)}
func save(t map[*int]int,p *int){leaf.Save(t,p)}
func pass(p,q *int){leaf.Set(p,q)}
func main(){m:=make(map[int]*int);k:=1;m[k]=cell(42);`+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flag := range []string{"-gcflags=all=", "-gcflags=all=-N -l"} {
				if out, err := build(t, dir, "-ownership", flag); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("want rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestPointerTableReject(t *testing.T) {
	const table = "m:=make(map[int]*int);k:=1;_=k;p:=cell(42);"
	for _, tc := range []struct{ name, body string }{
		{"after transfer", "m[k]=p;_=*p"},
		{"duplicate", "m[k]=p;m[2]=p"},
		{"nil", "m[k]=nil;_=*p"},
		{"unchecked", "m[k]=p;_=*m[k]"},
		{"absent", "m[k]=p;if v:=m[0];v!=nil{}else{_=*v}"},
		{"key deleted before guard", "m[k]=p;v,ok:=m[k];delete(m,k);if ok{_=*v}"},
		{"overwrite before guard", "m[k]=p;v:=m[k];m[k]=cell(2);if v!=nil{_=*v}"},
		{"branch invalidation", "m[k]=p;v,ok:=m[k];if k>0{clear(m)};if ok{_=*v}"},
		{"capture table before guard", "m[k]=p;v,ok:=m[k];func(){delete(m,k)}();if ok{_=*v}"},
		{"capture value before guard", "m[k]=p;v,ok:=m[k];func(){_=*v}();if ok{_=*v}"},
		{"interleaved entries", "m[k]=p;v:=m[k];q:=m[k];if q!=nil{*q=1};if v!=nil{_=*v}"},
		{"status overwritten", "m[k]=p;v,ok:=m[k+1];ok=true;if ok{_=*v}"},
		{"different status", "m[k]=p;v,ok:=m[k+1];{ok:=true;if ok{_=*v}};if ok{_=*v}"},
		{"guarded transfer", "m[k]=p;v,ok:=m[k];k++;if ok{m[k]=v}"},
		{"closed borrow", "m[k]=p;v,ok:=m[k];k++;if ok{_=*v};clear(m);if ok{_=*v}"},
		{"missing exit", "m[k]=p;v,ok:=m[k];if !ok{println(1)};_=*v"},
		{"unguarded after join", "m[k]=p;v,ok:=m[k];if ok{_=*v};_=*v"},
		{"unguarded after nested join", "m[k]=p;v:=m[k];if v!=nil{_=*v};if k>0{_=*v}"},
		{"stale after guard", "m[k]=p;v,ok:=m[k];if ok{_=*v};clear(m);if ok{_=*v}"},
		{"stale in another guard", "m[k]=p;v:=m[k];if v!=nil{_=*v};delete(m,k);q:=m[k];if q!=nil{*q=*v}"},
		{"capture after guard", "m[k]=p;v:=m[k];if v!=nil{_=*v};clear(m);defer func(){_=*v}()"},
		{"earlier borrow in tail", "m[k]=p;v:=m[k];if v==nil{return};q,ok:=m[k];if ok{_=*q};clear(m);_=*v"},
		{"stale after exit", "m[k]=p;v:=m[k];if v==nil{return};delete(m,k);_=*v"},
		{"intervening clear", "m[k]=p;v,ok:=m[k];clear(m);if !ok{return};_=*v"},
		{"wrong exit", "m[k]=p;v,ok:=m[k];if ok{return};_=*v"},
		{"lost projection", "m[k]=p;v,ok:=m[k];if !ok{return};clear(m);if *v==1{return}"},
		{"replacement reuse", "m[k]=p;if v:=m[k];v!=nil{m[k]=cell(*v+1);_=*v}"},
		{"key reuse", "m[k]=p;if v:=m[k];v!=nil{delete(m,*v);_=*v}"},
		{"replacement loop", "m[k]=p;if v:=m[k];v!=nil{for range 2{m[k]=cell(*v)}}"},
		{"early replacement", "m[k]=p;v,ok:=m[k];if !ok{return};m[k]=cell(*v);_=*v"},
		{"joined delete", "m[k]=p;if v,ok:=m[k];ok{if k>0{delete(m,k)};_=*v}"},
		{"loop backedge", "m[k]=p;if v,ok:=m[k];ok{for range 2{*v+=1;clear(m)}}"},
		{"continue backedge", "m[k]=p;if v:=m[k];v!=nil{for i:=range 2{if i==0{delete(m,k);continue};_=*v}}"},
		{"fallthrough delete", "m[k]=p;if v:=m[k];v!=nil{switch k{case 1:delete(m,k);fallthrough;case 2:_=*v}}"},
		{"switch exit", "m[k]=p;if v:=m[k];v!=nil{switch k{case 1:clear(m);break};_=*v}"},
		{"loop exit", "m[k]=p;if v:=m[k];v!=nil{for range 1{clear(m);break};_=*v}"},
		{"local alias", "m[k]=p;other:=k;if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local reassigned", "m[k]=p;other:=2;other=1;if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local increment", "m[k]=p;other:=0;other++;if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local parallel", "m[k]=p;other:=2;x:=1;other,x=x,other;_=x;if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local branch", "m[k]=p;other:=2;if k==1{other=1};if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local range", "m[k]=p;other:=2;for other=range 2{};if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local indirect", "m[k]=p;other:=2;r:=&other;*r=1;if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local capture", "m[k]=p;other:=2;func(){other=1}();if v:=m[k];v!=nil{delete(m,other);_=*v}"},
		{"local copy after change", "m[k]=p;other:=2;other=k;q:=other;if v:=m[k];v!=nil{delete(m,q);_=*v}"},
		{"local key before lookup", "m[k]=p;a:=2;a=k;if v:=m[a];v!=nil{delete(m,k);_=*v}"},
		{"local second iteration", "m[k]=p;other:=2;for range 2{if v:=m[k];v!=nil{delete(m,other);_=*v};other=1}"},
		{"local shadow", "m[k]=p;other:=2;if v:=m[k];v!=nil{if other==2{other:=1;delete(m,other)};_=*v}"},
		{"folded key", "m[3]=p;if v:=m[1+2];v!=nil{delete(m,3);_=*v}"},
		{"folded replacement", "m[3]=p;if v:=m[3];v!=nil{m[6/2]=cell(1);_=*v}"},
		{"unknown deletion", "m[1]=p;if v:=m[1];v!=nil{delete(m,k);_=*v}"},
		{"unknown borrow", "m[1]=p;if v:=m[k];v!=nil{delete(m,1);_=*v}"},
		{"same lookup after different key", "m[1]=p;if v:=m[1];v!=nil{m[2]=cell(5);if q:=m[1];q!=nil{*q++};_=*v}"},
		{"conditional deletion", "m[1]=p;v:=m[1];if k>0{delete(m,2)}else{delete(m,1)};if v!=nil{_=*v}"},
		{"backedge after other key", "m[1]=p;if v:=m[1];v!=nil{for range 2{delete(m,2);*v++;delete(m,1)}}"},
		{"delayed same key", "m[1]=p;v:=m[1];m[2]=cell(1);delete(m,1);if v!=nil{_=*v}"},
		{"table clear after other key", "m[1]=p;if v:=m[1];v!=nil{delete(m,2);clear(m);_=*v}"},
		{"nested lookup", "m[k]=p;if v:=m[k];v!=nil{if q:=m[k];q!=nil{*q=42};_=*v}"},
		{"switch init", "m[k]=p;if v:=m[k];v!=nil{switch delete(m,k);k{case 1:_=*v}}"},
		{"delete during loan", "m[k]=p;if v,ok:=m[k];ok{delete(m,k);_=*v}"},
		{"replace during loan", "m[k]=p;if v:=m[k];v!=nil{m[k]=cell(3);_=*v}"},
		{"clear during loan", "m[k]=p;if v,ok:=m[k];ok{clear(m);_=*v}"},
		{"conditional move", "if k>0{m[k]=p};_=*p"},
		{"pending defer", "defer read(p);m[k]=p"},
		{"other entry", "m[k]=p;if v:=m[k];v!=nil{m[2]=v}"},
		{"move loan", "m[k]=p;if v,ok:=m[k];ok{q:=v;_=*q}"},
		{"capture", "m[k]=p;if v,ok:=m[k];ok{defer func(){_=*v}()}"},
		{"address", "m[k]=p;if v,ok:=m[k];ok{read(&*v)}"},
		{"deferred loan", "m[k]=p;if v,ok:=m[k];ok{defer read(v)}"},
		{"async loan", "m[k]=p;if v,ok:=m[k];ok{go read(v)}"},
		{"indirect loan", "m[k]=p;if v,ok:=m[k];ok{f:=read;fp:=&f;(*fp)(v)}"},
		{"resolved after delete", "m[k]=p;if v,ok:=m[k];ok{f:=read;delete(m,k);f(v)}"},
		{"invalidating parallel assignment", "m[k]=p;if v,ok:=m[k];ok{*v,m[k]=0,cell(2)}"},
		{"invalid disjunction", "m[k]=p;if v,ok:=m[2];!ok || *v==0{*v=1}"},
		{"different guard", "m[k]=p;if v,ok:=m[2];k==0 || !ok || *v==0{}"},
		{"borrowed", "m[k]=p;v:=cell(1);bad(v)"},
		{"stack", "n:=3;m[k]=&n;_=*p"},
		{"loop", "for range 2 {m[k]=p}"},
		{"absent test", "m[k]=p;if v,ok:=m[2];!ok && *v!=0{}"},
		{"negated missing", "m[k]=p;if v,ok:=m[2];!(ok && *v!=0){_=*v}"},
		{"missing nil", "m[k]=p;if v:=m[2];!(v!=nil && *v!=0){_=*v}"},
		{"compared missing", "m[k]=p;if v,ok:=m[2];false==ok && *v!=0{}"},
		{"guard changed", "m[k]=p;if v,ok:=m[2];!(ok && *v!=0) && *v==1{}"},
		{"negated clear", "m[k]=p;if v,ok:=m[k];!(ok && *v>0){return}else{clear(m);_=*v}"},
		{"guard late delete", "m[k]=p;if v:=m[k];!(nil==v || *v<1){delete(m,k);_=*v}"},
		{"guard disjunction", "m[k]=p;if v,ok:=m[2];ok || *v!=0{}"},
		{"late guard", "m[k]=p;if v,ok:=m[2];*v!=0 && ok{}"},
		{"assign after lookup", "m[k]=p;if v,ok:=m[k];ok{v=cell(2);_=*v}"},
		{"wrong guard", "m[k]=p;if v,ok:=m[2];!ok{_=*v}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := selectFactory + "func read(*int){}\n"
			if tc.name == "borrowed" {
				src += "func bad(p *int){m:=make(map[int]*int);i:=1;m[i]=p}\n"
			}
			write(t, dir, "main.go", src+"func main(){"+table+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestPointerTableGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
	m:=make(map[int]*int)
	m[0]=cell(9)
	if p,ok:=m[0];ok && *p>0 && *p<10 {println("present")}
	if p,ok:=m[1];ok && *p!=0 {println("bad")}
	if p:=m[1];p!=nil && *p==1 {println("bad")}
	if p,ok:=m[0];!ok{return}else if *p!=9{return}
	if p:=m[0];p==nil{return}else if *p!=9{return}
	if p:=m[1];p==nil{println("absent")}else{_=*p}
}`)
	checkProfiles(t, dir, "present\nabsent\n")
}

func TestPointerTableWidths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func small(n byte)*[3]byte{p:=new([3]byte);p[2]=n;return p}
func large(n byte)*[9]byte{p:=new([9]byte);p[8]=n;return p}
func main(){
	a:=make(map[int]*[3]byte)
	b:=make(map[int]*[9]byte)
	for i:=range 512 {a[i]=small(byte(i)); b[i]=large(byte(i))}
	for i:=range 512 {
		if p,ok:=a[i];!ok{return}else if p[2]!=byte(i){return}
		if p,ok:=b[i];!ok{return}else if p[8]!=byte(i){return}
		delete(a,i)
		delete(b,i)
		a[i+512]=new([3]byte)
		b[i+512]=new([9]byte)
	}
	for i:=range 512{
		if p,ok:=a[i+512];!ok{return}else if p[2]!=0{return}
		if p,ok:=b[i+512];!ok{return}else if p[8]!=0{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerTableExclusive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Pair struct{ A,B int }
func main(){
	m:=make(map[int]*int)
	for i:=range 1024 {
		k:=i%17
		if p,ok:=m[k]; ok {
			*p++
		} else {
			m[k]=cell(1)
		}
	}
	total:=0
	for k:=range 17{
		if p,ok:=m[k]; !ok || *p<=0 {return} else {total+=*p;*p=0}
		if p:=m[k]; p==nil || *p!=0 {return} else {*p+=2}
		if p:=m[k];p!=nil && *p==2 {*p--}else{return}
	}
	pairs:=make(map[string]*Pair)
	pairs["key"]=new(Pair)
	if v,ok:=pairs["key"];ok{v.A=total;v.B++;v.A,v.B=v.B,v.A}
	if v:=pairs["key"];v!=nil && v.A==1 && v.B==1024 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerTablePresence(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func read(k int)int{
 m:=make(map[int]*int)
 m[1]=cell(21)
 v,ok:=m[k]
 if !(ok && *v>0) || *v!=21{return 0}
 return *v
}
func main(){
 m:=make(map[int]*int)
 m[1]=cell(21)
 for i:=range 2 {
  if v,ok:=m[i]; !(ok && *v==21){if i!=0{return}}else if *v!=21{return}
  if v:=m[i]; !(nil==v || *v<1) && *v<22{if i!=1{return}}else if i!=0{return}
  if v,ok:=m[i]; false!=ok && *v>0{if i!=1{return}}else if i!=0{return}
  if v,ok:=m[i]; ok!=true || *v!=21{if i!=0{return}}else if *v!=21{return}
  if v:=m[i]; !(nil!=v && *v==21){if i!=0{return}}else if *v!=21{return}
 }
 if read(0)+read(1)==21{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Two different keys have distinct owners. Keep an inline value live
// across several growth boundaries, including a store before its test.
func TestPointerTableDisjoint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Key uint64
const last Key = 1<<64-1
func main(){
 m:=make(map[Key]*int)
 m[last]=cell(1)
 p,ok:=m[last]
 m[0]=cell(2)
 if ok{
  if q:=m[0];q!=nil{*p+=*q;*q+=*p}
  m[1]=cell(1);m[2]=cell(2);m[3]=cell(3);m[4]=cell(4)
  m[5]=cell(5);m[6]=cell(6);m[7]=cell(7);m[8]=cell(8)
  m[9]=cell(9);m[10]=cell(10);m[11]=cell(11);m[12]=cell(12)
  delete(m,3)
  if q,found:=m[0];found{*p+=*q}
  for range 3{m[2]=cell(*p);*p++}
  println(*p)
 }
 if x:=m[last];x!=nil{println(*x)}
 flags:=make(map[bool]*int)
 flags[false]=cell(7)
 if x:=flags[false];x!=nil{
  flags[true]=cell(2)
  if y:=flags[true];y!=nil{*x+=*y}
  delete(flags,true)
  println(*x)
 }
 words:=make(map[string]*int)
 words["a"]=cell(13)
 a:=words["a"]
 words["a\x00"]=cell(21)
 if a!=nil{if b:=words["a\x00"];b!=nil{*a+=*b};println(*a)}
}`)
	checkProfiles(t, dir, "11\n11\n9\n34\n")
}

// Copies of an immutable local have the same key. The key proof must
// not release a borrowed inline slot when insertion grows the table.
func TestPointerTableLocalKeys(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Key int
func main(){
 m:=make(map[Key]*int)
 a,b:=Key(1),Key(-1)
 x:=a
 y:=b
 m[x]=cell(20)
 p,ok:=m[x]
 m[y]=cell(22)
 if ok{
  m[2]=cell(0);m[3]=cell(0);m[4]=cell(0)
  if q:=m[b];q!=nil{*p+=*q}
  delete(m,y)
  println(*p)
 }
 words:=make(map[string]*int)
 left,right:="abc","ab"
 words[left]=cell(3)
 if v:=words[left];v!=nil{words[right]=cell(4);println(*v)}
 flags:=make(map[bool]*int)
 yes,no:=true,false
 flags[no]=cell(5)
 if v:=flags[no];v!=nil{flags[yes]=cell(6);println(*v)}
 for range 3{
  k:=Key(10)
  if v,ok:=m[x];ok{m[k]=cell(*v);*v++}
 }
 if v,ok:=m[a];ok{println(*v)}
}`)
	checkProfiles(t, dir, "42\n3\n5\n45\n")
}
