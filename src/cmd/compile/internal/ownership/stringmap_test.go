// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStringMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type K string
type V int16
type Table map[K]V
func key(n *int,k K) K {*n=*n*10+1;return k}
func amount(n *int) V {*n=*n*10+2;return 3}
func run(s string)bool{
 if len(s)<1{return false}
	n:=0
	m:=make(Table,10)
	m[key(&n,"a")]+=amount(&n)
	if n!=12 || m[K(s[1:])]!=3 {return false}
	m["a"]--
	m[""]=0
	m["a\x00"]=7
	m["\xff"]=9
	m["aa"]=11
	m["ab"]=12
	m["ac"]=13
	m["ad"]=14
	m["ae"]=15
	m["af"]=16
	m["ag"]=17
	if len(m)!=11{return false}
	if v,ok:=m[""];!ok||v!=0{return false}
	delete(m,K(s[1:]))
	delete(m,"a")
	if v,ok:=m["a"];ok||v!=0{return false}
	if len(m)!=10||m["a\x00"]!=7||m["\xff"]!=9||m["aa"]!=11||m["ag"]!=17{return false}
	clear(m)
	if len(m)!=0{return false}
	m["aa"]=42
	b:=make(map[string]bool)
	b[s]=true
	return m["aa"]==42 && b["xa"]
}
func main(){if run("xa"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringMapGeneric(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Label string
func get[K comparable](k K)int{m:=make(map[K]int);m[k]=4;m[k]++;v,ok:=m[k];delete(m,k);if ok && len(m)==0{return v};return 0}
func main(){if get(1)+get("x")+get(Label("a"))==15{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringOwnerMap(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
	m:=make(map[string]*int)
	m[""]=cell(3)
	m["x"]=cell(5)
	m["x\x00"]=cell(7)
	m["x"]=cell(*m["x"]+1)
	delete(m,"")
	if len(m)!=2 || *m["x"]!=6 || *m["x\x00"]!=7{return}
	clear(m)
	if len(m)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestStringMapUpdate(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Small int8
func key(n *int)string{*n=*n*10+1;return "a"}
func delta(n *int)Small{*n=*n*10+2;return -2}
func main(){
	m:=make(map[string]Small)
	n:=0
	m["a"]=127
	m["a"]++
	if m["a"]!=-128{return}
	m[key(&n)]+=delta(&n)
	if n!=12 || m["a"]!=126{return}
	m[key(&n)]-=delta(&n)
	if n!=1212 || m["a"]!=-128{return}
	m["b"]+=m["a"]
	if len(m)!=2||m["b"]!=-128{return}
	u:=make(map[string]uint64)
	u["a"]--
	if u["a"]!=^uint64(0){return}
	u["a"]++
	if v,ok:=u["a"];!ok||v!=0{return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
