// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestListTemps(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"forward", `
func pairs(s string) []string {return strings.Split(s, ",")}
func main(){
 a:=pairs("a,b")
 if len(a)==2&&a[0]=="a"&&a[1]=="b"{println("ok")}
}`},
		{"fields", `
func main(){
 n:=0
 for _,s:=range strings.Fields("a b cd"){n+=len(s)}
 if n==4{println("ok")}
}`},
		{"evaluate", `
func fields(s string)[]string{println("once");return strings.Fields(s)}
func main(){
 b:=[]byte("abc def")
 input:=string(b)
 n:=0
 for i,s:=range fields(input){
   b[0]='z'
   if i==0{if s!="abc"{return};continue}
   n+=len(s)
   break
 }
 if n==3{println("ok")}
}`},
		{"nested", `
func count(s string)int{
 total:=0
 for _,line:=range strings.Split(s,";"){
   for _,v:=range strings.Fields(line){
    if v=="stop"{return total}
    total+=len(v)
   }
 }
 return 0
}
func main(){
 for range 100{
  if count("one two;three stop;four")!=11{return}
 }
 println("ok")
}`},
		{"nil", `
func main(){
 for range strings.SplitN("a b"," ",0){return}
 println("ok")
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"strings\"\n"+tc.body)
			want := "ok\n"
			if tc.name == "evaluate" {
				want = "once\n" + want
			}
			checkProfiles(t, dir, want)
		})
	}
}

func TestListOperands(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func fields(s string)[]string{println(s);return strings.Fields(s)}
func total(a,b []string)int{return len(a)+len(b)}
func skip() bool{return true}
func main(){
 b0:=[]byte("red blue");s:=string(b0)
 fields(s)
 _=fields("one")
 a,b:=len(fields("two three")),cap(fields("four"))
 if a!=2||b!=1{return}
 if skip()||len(fields("wrong"))!=0{
  if total(fields("five"),fields("six seven"))==3{println("ok")}
 }
}`)
	checkProfiles(t, dir, "red blue\none\ntwo three\nfour\nfive\nsix seven\nok\n")
}

func TestListTempReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"capture", `for _,item:=range strings.Fields(s){defer func(){println(item)}()}`},
		{"retain", `var result []string;for _,item:=range strings.Fields(s){result=append(result,item)};println(len(result))`},
		{"reassign", `var item string;for _,item=range strings.Fields(s){};println(item)`},
		{"delayed", `defer read(strings.Fields(s))`},
		{"escape", `var sink string;for _,item:=range strings.Fields(s){sink=item};println(sink)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "strings"
func read(a []string){println(len(a))}
func main(){b0:=[]byte("one two");s:=string(b0);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestListInputs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "strings"
func Tokens(s string)[]string{return strings.Fields(s)}
func Pack(s string)string{return strings.Join(Tokens(s),":")}
`)
	write(t, dir, "main.go", `package main
import("strings";"example.org/check/leaf")
func values(s string)[]string{println("values");return leaf.Tokens(s)}
func separator()int{println("separator");return 1}
func pack(a []string,n int)string{
 if n>0{return strings.Join(a,"/")}
 return strings.Join(a,"")
}
func main(){
 b:=[]byte(" one two ")
 z:=pack(values(string(b)),separator())
 if z!="one/two"{return}
 s:=string(b)
 a:=strings.Join(strings.Split(leaf.Pack(s),":")," ")
 if a!="one two"{return}
 n:=0
 for _,v:=range strings.Fields(strings.TrimSpace(s)){n+=len(v)}
 if n!=6{return}
 c:=strings.Fields(s+"three")
 b[1]='z'
 println(strings.Join(c,"/"))
}`)
	checkProfiles(t, dir, "values\nseparator\none/two/three\n")
}

func TestListInputEscape(t *testing.T) {
	for _, body := range []string{
		`return strings.Fields(s+"x")`,
		`return strings.Fields(strings.Join(strings.Fields(s),"+"))`,
		`return strings.Fields(strings.TrimSpace(other))`,
	} {
		dir := setup(t)
		write(t, dir, "main.go", `package main
import "strings"
func bad(s,other string)[]string{`+body+`}
func main(){a:=bad("a","b");println(len(a))}`)
		rejectProfiles(t, dir)
	}
}
