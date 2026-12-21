// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package csv counts records in comma-separated input. It follows the
// quoting, blank-line and field-count rules of encoding/csv.NewReader.
package csv

const (
	start = iota
	field
	plain
	quoted
	afterQuote
)

// Counter only retains the parser state between calls. Its zero value
// accepts input at the beginning of a record.
type Counter struct {
	state               int
	cr                  bool
	commas, width, rows uint64
}

func (c *Counter) finishRow() bool {
	if c.state == start {
		return true
	}
	width := c.commas + 1
	if c.rows == 0 {
		c.width = width
	}
	if width != c.width {
		return false
	}
	c.rows++
	c.commas = 0
	c.state = start
	return true
}

func (c *Counter) consume(b byte) bool {
	if c.state == quoted {
		if b == '"' {
			c.state = afterQuote
		}
		return true
	}
	switch b {
	case '"':
		if c.state == plain {
			return false
		}
		c.state = quoted
	case ',':
		c.commas++
		c.state = field
	case '\n':
		return c.finishRow()
	default:
		if c.state == afterQuote {
			return false
		}
		c.state = plain
	}
	return true
}

// Feed consumes one chunk and reports whether parsing can continue.
// A CR before LF or at EOF is discarded, even across chunk boundaries.
func (c *Counter) Feed(p []byte) bool {
	for _, b := range p {
		if c.cr && b != '\n' && !c.consume('\r') {
			return false
		}
		c.cr = b == '\r'
		if !c.cr && !c.consume(b) {
			return false
		}
	}
	return true
}

// Finish ends the input and returns the row count and common width.
// The final record need not end with a newline.
func (c *Counter) Finish() (uint64, uint64, bool) {
	if c.state == quoted || !c.finishRow() {
		return 0, 0, false
	}
	return c.rows, c.width, true
}
