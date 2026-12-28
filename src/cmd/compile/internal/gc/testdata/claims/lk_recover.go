// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Lk_recover has a parser that panics with its error, as in the program apps.
package main

import (
	"fmt"
	"strconv"

	"progs/live"
)

type syntaxError struct {
	pos int
	msg string
}

type parser struct {
	input string
	pos   int
}

func (p *parser) fail(format string, args ...any) {
	panic(&syntaxError{p.pos, fmt.Sprintf(format, args...)})
}

func (p *parser) number() int {
	start := p.pos
	for p.pos < len(p.input) && '0' <= p.input[p.pos] && p.input[p.pos] <= '9' {
		p.pos++
	}
	n, err := strconv.Atoi(p.input[start:p.pos])
	if err != nil {
		p.fail("number: %v", err)
	}
	return n
}

func (p *parser) sum() int {
	terms := []int{p.number()}
	for p.pos < len(p.input) {
		if p.input[p.pos] != '+' {
			p.fail("unexpected %q", p.input[p.pos])
		}
		p.pos++
		terms = append(terms, p.number())
	}
	x := 0
	for _, t := range terms {
		x += t
	}
	return x
}

func evaluate(input string) (x int, err error) {
	defer func() {
		switch e := recover().(type) {
		case nil:
		case *syntaxError:
			err = fmt.Errorf("%q, position %d: %s", input, e.pos, e.msg)
		default:
			panic(e)
		}
	}()
	return (&parser{input: input}).sum(), nil
}

func round(i int) {
	n := strconv.Itoa(i)
	x, err := evaluate("1+2+" + n)
	live.Check(x == i+3 && err == nil, "sum")
	_, err = evaluate(n + "+3+")
	live.Churn()
	live.Check(err != nil && err.Error()[:1] == `"`, "error")
}

func main() { live.Open("lk_recover", "claims of frames that a panic unwinds", round) }
