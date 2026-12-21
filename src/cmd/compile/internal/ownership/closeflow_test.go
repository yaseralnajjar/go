// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestChannelClosePaths(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"conditional", "if len(c)==0 {close(c)}"},
		{"alternate", "if len(c)==0 {close(c)} else {c<-2;close(c)}"},
		{"retire", "if len(c)==0 {close(c);return};c<-2;close(c)"},
		{"switch", "switch len(c){case 0:close(c);default:c<-3;close(c)}"},
		{"loop", "for {close(c);break}"},
		{"labeled", "outer: for {switch len(c){case 0:close(c);break outer};c<-1}"},
		{"select", "select{case c<-1:close(c);default:close(c)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func finish(c chan int){`+tc.body+`}
func main(){c:=make(chan int);go finish(c);for range c{};println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChannelClosePointerPaths(t *testing.T) {
	const source = `package main
func watch(c <-chan *int, done chan<- int){for range c{};done<-1}
func main(){
	c:=make(chan *int)
	done:=make(chan int)
	go watch(c,done)
	if len(c)==0{close(c)}
`
	for _, tc := range []struct {
		name, body string
		safe       bool
	}{
		{"guarded", "select{case p,ok:=<-c:if ok{println(*p)}}", true},
		{"unguarded", "p:=<-c;println(*p)", false},
		{"second receive", "select{case _,ok:=<-c:if !ok{p:=<-c;println(*p)}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", source+tc.body+`
	<-done
	println("pass")
}`)
			if tc.safe {
				checkProfiles(t, dir, "pass\n")
			} else {
				rejectProfilesWith(t, dir, "cannot prove exclusive close")
			}
		})
	}
}
