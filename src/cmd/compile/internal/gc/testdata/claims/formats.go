// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Formats checks fmt and encoding/json.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"progs/live"
)

type point struct{ X, Y int }

func (p point) String() string { return fmt.Sprintf("<%d %d>", p.X, p.Y) }

type person struct {
	Name    string            `json:"name"`
	Age     int               `json:"age,omitempty"`
	Friends []*person         `json:"friends,omitempty"`
	Tags    map[string]string `json:"tags,omitempty"`
	Any     any               `json:"any"`
	Raw     json.RawMessage   `json:"raw,omitempty"`
}

func round(i int) {
	p := &point{i, 1}
	s := fmt.Sprintf("%v %+v %v %q %s %x %T", p, []any{i, nil, "a"}, map[string]int{"b": 2, "a": 1}, "q", errors.New("e"), "z", p)
	live.Churn()
	want := fmt.Sprint("<", i, " 1> [", i, " <nil> a] map[a:1 b:2] \"q\" e 7a *main.point")
	live.Check(s == want, s)

	var n int
	var word string
	_, err := fmt.Sscanf(fmt.Sprintf("%d word%d", i, i), "%d %s", &n, &word)
	live.Churn()
	live.Check(err == nil && n == i && word == fmt.Sprint("word", i), "Sscanf")

	in := &person{
		Name:    fmt.Sprint("n", i),
		Age:     i,
		Friends: []*person{{Name: "f", Any: 1.5}, {Name: "g", Any: []any{"x", nil}}},
		Tags:    map[string]string{"k": "v", "a": "<b>"},
		Any:     map[string]any{"z": true},
		Raw:     json.RawMessage(`[1,2]`),
	}
	data, err := json.Marshal(in)
	live.Check(err == nil, "Marshal")
	live.Churn()

	out := new(person)
	live.Check(json.Unmarshal(data, out) == nil, "Unmarshal")
	again, _ := json.Marshal(out)
	in, out = nil, nil
	live.Churn()
	live.Check(bytes.Equal(data, again), string(again))

	var tree any
	live.Check(json.Unmarshal(data, &tree) == nil, "Unmarshal into an interface")
	data = nil
	live.Churn()
	friend := tree.(map[string]any)["friends"].([]any)[1].(map[string]any)
	tree = nil
	live.Churn()
	live.Check(friend["name"] == "g" && friend["any"].([]any)[0] == "x", "part of a tree")

	d := json.NewDecoder(strings.NewReader(`{"X":1} {"X":2,"Y":3} {"X":"bad"}`))
	sum := 0
	for {
		var q point
		err = d.Decode(&q)
		if err != nil {
			break
		}
		sum += q.X + q.Y
	}
	var wrong *json.UnmarshalTypeError
	live.Check(sum == 6 && errors.As(err, &wrong) && wrong.Field == "X", "Decoder")

	fmt.Fprintf(io.Discard, "%v %v %v\n", in, wrong, friend)
}

func main() { live.Main("formats", round) }
