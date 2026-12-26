// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// Fold orbits need not contain just a lowercase and uppercase rune.
// Compare every mapping, including gaps and multi-member orbits.
func TestUnicodeFold(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
import "unicode"
type run struct { first, delta rune }
var changes = [8192]run{
`)
	var last rune
	count := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		d := unicode.SimpleFold(r) - r
		if r == 0 || d != last {
			fmt.Fprintf(&src, "{%d,%d},\n", r, d)
			count++
			last = d
		}
	}
	if count >= 8192 {
		t.Fatal("increase fold table size")
	}
	src.WriteString(`{0x110000,0},
}
func main(){
    if unicode.SimpleFold(-1)!=-1||unicode.SimpleFold(0x110000)!=0x110000||unicode.SimpleFold(-1<<31)!=-1<<31||unicode.SimpleFold(1<<31-1)!=1<<31-1{return}
    k:=0
    for i:=range 0x110000{
        r:=rune(i)
        if r==changes[(k+1)&8191].first{k++}
        if unicode.SimpleFold(r)!=r+changes[k&8191].delta{return}
    }
    println("ok")
}`)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

const lookupSource = `package leaf
type row struct { id, value int }
var rows=[]row{{1,4},{7,17}}
var alias=rows
func find(s []row, key int) *row {
    for i:=range s {
        p:=&s[i]
        if p.id==key{return p}
    }
    return nil
}
func value(p *row) int{return p.value}
func Read(key int) int{
    if p:=find(alias,key);p!=nil{return value(p)}
    return -1
}
`

const lookupMain = `package main
import "example.org/check/leaf"
func main(){if leaf.Read(7)==17&&leaf.Read(3)==-1&&leaf.Read(1)==4{println("ok")}}
`

func TestFrozenLookup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", lookupSource)
	write(t, dir, "main.go", lookupMain)
	checkProfiles(t, dir, "ok\n")
}

func TestMixedLookupOrigins(t *testing.T) {
	dir := setup(t)
	src := strings.Replace(lookupSource, "if p:=find", "local:=make([]row,1);local[0].id=4;if q:=find(local,key);q!=nil{return q.id};if p:=find", 1)
	write(t, dir, "leaf/leaf.go", strings.ReplaceAll(src, "find", "Find"))
	write(t, dir, "main.go", strings.Replace(lookupMain, "if leaf.Read", "if leaf.Read(4)==4&&leaf.Read", 1))
	checkProfiles(t, dir, "ok\n")
}

func TestFrozenLookupReject(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"mutate rows", "if p:=find", "rows[0].value=0;if p:=find"},
		{"mutate alias", "if p:=find", "alias[0].id=0;if p:=find"},
		{"rebind", "if p:=find", "alias=rows;if p:=find"},
		{"bulk clear", "if p:=find", "clear(alias);if p:=find"},
		{"mutate input", "p:=&s", "s[i].value=0;p:=&s"},
		{"mutate result", "return value(p)", "p.id=0;return value(p)"},
		{"mutate through helper", "return p.value", "p.value=0;return p.value"},
		{"nil edge", "return value(p)}", "return value(p)}else{return p.id}"},
		{"inverted test", "p!=nil", "p==nil"},
		{"unguarded", "if p:=find(alias,key);p!=nil{return value(p)}", "p:=find(alias,key);return p.id"},
		{"captured result", "return value(p)", "return func()int{return p.value}()"},
		{"mutable argument overlap", "if p:=find", "local:=make([]row,1);if q:=find(local,key);q!=nil{local[0].id++;return q.id};if p:=find"},
		{"indirect", "if p:=find", "f:=find;fp:=&f;if p:=(*fp)"},
		{"owned result", "func Read", "func escape()*row{return find(rows,1)};func Read"},
		{"exported write", "func value(p *row) int{return", "func value(p *row) int{p.id++;return"},
		{"local return", "return nil", "x:=row{};return &x"},
		{"mixed owner", "return nil", "return new(row)"},
		{"reset pointer", "if p.id", "p=new(row);if p.id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := strings.ReplaceAll(lookupSource, tc.from, tc.to)
			if source == lookupSource {
				t.Fatal("unchanged source")
			}
			if tc.name == "exported write" {
				source = strings.ReplaceAll(source, "find", "Find")
			}
			if tc.name == "owned result" {
				source = strings.Replace(source, "if p:=find", "e:=escape();if e.id==key{return 1};if p:=find", 1)
			}
			write(t, dir, "leaf/leaf.go", source)
			write(t, dir, "main.go", lookupMain)
			rejectTable(t, dir)
		})
	}
}

// SpecialCase searches a caller-supplied slice and falls back to the
// package tables. SimpleFold also calls the same lookup on static data.
func TestUnicodeSpecialCase(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
import "unicode"
func main() {
`)
	rules := unicode.TurkishCase
	fmt.Fprintf(&src, "c := make(unicode.SpecialCase, %d)\n", len(rules))
	for i, interval := range rules {
		fmt.Fprintf(&src, "c[%d].Lo = %d; c[%d].Hi = %d\n", i, interval.Lo, i, interval.Hi)
		for k, delta := range interval.Delta {
			fmt.Fprintf(&src, "c[%d].Delta[%d] = %d\n", i, k, delta)
		}
	}
	src.WriteString(`
	var hash uint64
	for r := rune(-1); r <= unicode.MaxRune+1; r++ {
		hash = hash*1000003 + uint64(c.ToLower(r))
		hash = hash*1000003 + uint64(c.ToUpper(r))
		hash = hash*1000003 + uint64(c.ToTitle(r))
		hash = hash*1000003 + uint64(unicode.SimpleFold(r))
	}
	println(hash)
}`)
	var hash uint64
	for r := rune(-1); r <= unicode.MaxRune+1; r++ {
		hash = hash*1000003 + uint64(rules.ToLower(r))
		hash = hash*1000003 + uint64(rules.ToUpper(r))
		hash = hash*1000003 + uint64(rules.ToTitle(r))
		hash = hash*1000003 + uint64(unicode.SimpleFold(r))
	}
	dir := setup(t)
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, fmt.Sprintln(hash))
}
