// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_std uses packages of the standard library that handle many small objects,
// with reflection, caches, or code in assembly.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"net/netip"
	"regexp"
	"strings"
	"unique"

	"progs/live"
)

type person struct {
	Name    string            `json:"name" xml:"name,attr"`
	Friends []*person         `json:"friends,omitempty" xml:"friend"`
	Tags    map[string]string `json:"tags,omitempty" xml:"-"`
	Extra   any               `json:"extra,omitempty" xml:"-"`
}

func newPerson(i int) *person {
	p := &person{Name: fmt.Sprint("p", i), Tags: map[string]string{}}
	for j := range 3 {
		p.Friends = append(p.Friends, &person{Name: fmt.Sprint("f", i, "-", j)})
		p.Tags[fmt.Sprint("k", j)] = fmt.Sprint("v", i+j)
	}
	return p
}

func (p *person) check(q *person) {
	live.Churn()
	live.Check(p.Name == q.Name && len(p.Friends) == len(q.Friends), "person")
	for i := range p.Friends {
		live.Check(p.Friends[i].Name == q.Friends[i].Name, "friend")
	}
}

func encodings(i int) {
	p := newPerson(i)
	p.Extra = map[string]any{"list": []any{1.5, "x", nil, true}, "n": float64(i)}
	b, err := json.MarshalIndent(p, "", " ")
	live.Check(err == nil, "json.Marshal")
	q := new(person)
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	live.Check(d.Decode(q) == nil, "json.Unmarshal")
	p.check(q)
	live.Check(q.Tags["k2"] == fmt.Sprint("v", i+2) && q.Extra.(map[string]any)["list"].([]any)[1] == "x", "json")
	err = json.Unmarshal([]byte(`{"name": [1]}`), q)
	live.Churn()
	live.Check(strings.Contains(err.Error(), "person.name"), "json error")

	b, err = xml.Marshal(p)
	live.Check(err == nil, "xml.Marshal")
	q = new(person)
	live.Check(xml.Unmarshal(b, q) == nil, "xml.Unmarshal")
	p.check(q)
}

func texts(i int) {
	text := fmt.Sprintf("hi p%d<F%d-0><F%d-1><F%d-2>v%d", i, i, i, i, i)
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	io.WriteString(z, text)
	live.Check(z.Close() == nil, "gzip.Writer")
	r, err := gzip.NewReader(&buf)
	live.Check(err == nil, "gzip.NewReader")
	b, err := io.ReadAll(r)
	live.Churn()
	live.Check(err == nil && string(b) == text, "gzip")

	re := regexp.MustCompile(`(\w+)-(\d+)`)
	s := re.ReplaceAllStringFunc(text, func(s string) string { return re.ReplaceAllString(s, "$2:$1") })
	live.Churn()
	live.Check(strings.Contains(s, fmt.Sprintf("<1:F%d>", i)), "regexp")
	m := re.FindAllStringSubmatch(text, -1)
	live.Check(len(m) == 3 && m[2][2] == "2", "submatch")
}

func numbers(i int) {
	x := new(big.Int).Exp(big.NewInt(int64(i+3)), big.NewInt(200), nil)
	y, ok := new(big.Int).SetString(x.String(), 10)
	live.Churn()
	live.Check(ok && x.Cmp(y) == 0, "number")
	z := new(big.Int).ModInverse(big.NewInt(int64(2*i+1)), new(big.Int).Lsh(big.NewInt(1), 300))
	live.Check(z.Mul(z, big.NewInt(int64(2*i+1))).Bit(0) == 1, "inverse")

	h := sha256.New()
	io.Copy(h, io.LimitReader(strings.NewReader(strings.Repeat("x", 5000)), 4000))
	live.Check(len(hex.EncodeToString(h.Sum(nil))) == 64, "hash")

	a := netip.MustParseAddr("fe80::1%eth" + fmt.Sprint(i%7))
	u, v := unique.Make(fmt.Sprint("u", i%7)), unique.Make(fmt.Sprint("u", i%7))
	live.Churn()
	live.Check(u == v && u.Value() == fmt.Sprint("u", i%7) && a.Zone() == fmt.Sprint("eth", i%7), "unique")
}

func round(i int) {
	encodings(i)
	texts(i)
	numbers(i)
}

func main() { live.Main("rv_std", round) }
