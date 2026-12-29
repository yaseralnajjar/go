// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Text checks strings and byte slices that share storage, in particular results
// that are an operand of the call.
package main

import (
	"bytes"
	"strconv"
	"strings"

	"progs/live"
)

type record struct{ key, value, rest string }

//go:noinline
func line(i int) string { return "  key" + strconv.Itoa(i) + "=value" + strconv.Itoa(i) + ";rest  " }

//go:noinline
func parse(s string) *record {
	s = strings.TrimSpace(s)
	pair, rest, _ := strings.Cut(s, ";")
	key, value, _ := strings.Cut(pair, "=")
	return &record{key, value, rest}
}

//go:noinline
func join(a, b string) string { return a + b }

//go:noinline
func appendNumber(b []byte, i int) []byte {
	b = strconv.AppendInt(b, int64(i), 10)
	b = strconv.AppendQuote(b, "x")
	b = strconv.AppendBool(b, true)
	return strconv.AppendFloat(b, 1.5, 'g', -1, 64)
}

func round(i int) {
	n := strconv.Itoa(i)

	r := parse(line(i))
	live.Churn()
	live.Check(r.key == "key"+n && r.value == "value"+n && r.rest == "rest", "parts of a line")

	// The array belongs to the caller of AppendInt before and after the call.
	b := appendNumber(make([]byte, 0, 100), i)
	live.Churn()
	live.Check(string(b) == n+`"x"true1.5`, "append to a buffer")
	live.Check(string(appendNumber(nil, i)) == n+`"x"true1.5`, "append to nil")

	// If one string is empty, the result is the other one.
	long := strings.Repeat("ab", 40) + n
	s := join(long, "")
	t := join("", long)
	long = ""
	live.Churn()
	live.Check(s == t && len(s) == 80+len(n), "concatenation with an empty string")

	u := strings.TrimPrefix(strings.TrimSuffix(line(i), "  "), "  ")
	v := strings.ReplaceAll(u, "no such text", "")
	u = ""
	live.Churn()
	live.Check(strings.HasPrefix(v, "key") && strings.HasSuffix(v, "rest"), "trim and replace")

	fields := bytes.Fields([]byte(line(i) + line(i+1)))
	live.Churn()
	live.Check(len(fields) == 2 && bytes.HasPrefix(fields[1], []byte("key")), "fields")

	m := map[string]int{}
	key := []byte("key" + n)
	m[string(key)] = i
	key[0] = 'x'
	live.Churn()
	live.Check(m["key"+n] == i && m[string(key)] == 0, "bytes as a key")

	runes := []rune(line(i))
	live.Churn()
	live.Check(string(runes) == line(i), "runes")
	live.Check(strings.ToUpper("abc"+n) == "ABC"+n && string(rune('a'+i%26)) != "", "new strings")

	sum := 0
	for _, f := range strings.Split(strings.Repeat(n+",", 10), ",") {
		k, _ := strconv.Atoi(f)
		sum += k
	}
	live.Check(sum == 10*i, "split")
}

func main() { live.Main("text", round) }
