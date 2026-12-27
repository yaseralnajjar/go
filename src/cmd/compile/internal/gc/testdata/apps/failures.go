// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
)

var errNotFound = errors.New("not found")

// A fieldError says which field of the input is wrong.
type fieldError struct {
	field string
	err   error
}

func (e *fieldError) Error() string { return e.field + ": " + e.err.Error() }
func (e *fieldError) Unwrap() error { return e.err }

func lookup(id int) (string, error) {
	switch id % 4 {
	case 0:
		return "item" + strconv.Itoa(id), nil
	case 1:
		return "", fmt.Errorf("lookup %d: %w", id, errNotFound)
	case 2:
		_, err := strconv.Atoi("x" + strconv.Itoa(id))
		return "", &fieldError{"id", err}
	}
	return "", errors.Join(&fs.PathError{Op: "open", Path: "items", Err: fs.ErrPermission}, errNotFound)
}

// failures passes errors on, and tells them apart.
func failures(w io.Writer, n int) error {
	for i := range 4 {
		name, err := lookup(n + i)
		if err != nil {
			err = fmt.Errorf("round %d: %w", n, err)
		}
		var field *fieldError
		var num *strconv.NumError
		var path *fs.PathError
		switch {
		case err == nil:
			fmt.Fprintln(w, name)
		case errors.As(err, &field) && errors.As(err, &num):
			fmt.Fprintln(w, "bad", field.field, num.Num, "in", err)
		case errors.As(err, &path):
			fmt.Fprintln(w, path.Path, errors.Is(err, errNotFound), errors.Is(err, fs.ErrPermission))
		case errors.Is(err, errNotFound):
			fmt.Fprintln(w, "nothing:", err)
		default:
			return err
		}
	}
	return nil
}

type syntaxError struct {
	pos int
	msg string
}

// A parser computes sums of products. It stops by a panic, like many parsers do.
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
	x, err := strconv.Atoi(p.input[start:p.pos])
	if err != nil {
		p.fail("no number: %v", err)
	}
	return x
}

func (p *parser) product() int {
	x := p.number()
	for p.pos < len(p.input) && p.input[p.pos] == '*' {
		p.pos++
		x *= p.number()
	}
	return x
}

func (p *parser) sum() int {
	terms := []int{p.product()}
	for p.pos < len(p.input) {
		if p.input[p.pos] != '+' {
			p.fail("unexpected %q", p.input[p.pos])
		}
		p.pos++
		terms = append(terms, p.product())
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

// element panics if there is no such element.
func element(list []string, i int) (s string, err error) {
	defer func() {
		if e, ok := recover().(error); ok {
			err = fmt.Errorf("element: %w", e)
		}
	}()
	return list[i], nil
}

// recovered goes on after a panic.
func recovered(w io.Writer, n int) error {
	for _, input := range []string{"1+2*" + strconv.Itoa(n), "2*3+", "4-1"} {
		x, err := evaluate(input)
		fmt.Fprintln(w, x, err)
	}
	s, err := element([]string{"a", "b"}, n%4)
	_, err = fmt.Fprintln(w, s, err)
	return err
}
