// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Lru is a small cache with a doubly linked list. Its entries refer to each
// other, so it cuts the links of each entry that it removes.
package main

import (
	"strconv"

	"progs/live"
)

type entry struct {
	key        string
	value      *value
	prev, next *entry
}

type value struct{ v int }

// A cache is a ring of entries, whose root is the cache itself.
type cache struct {
	max     int
	entries map[string]*entry
	root    entry
}

func newCache(max int) *cache {
	c := &cache{max: max, entries: make(map[string]*entry)}
	c.root.prev, c.root.next = &c.root, &c.root
	return c
}

// unlink cuts both links of e and those that refer to it.
func (e *entry) unlink() {
	e.prev.next, e.next.prev = e.next, e.prev
	e.prev, e.next = nil, nil
}

func (c *cache) pushFront(e *entry) {
	e.prev, e.next = &c.root, c.root.next
	e.prev.next, e.next.prev = e, e
}

func (c *cache) get(key string) *value {
	e := c.entries[key]
	if e == nil {
		return nil
	}
	e.unlink()
	c.pushFront(e)
	return e.value
}

func (c *cache) put(key string, v *value) {
	if e := c.entries[key]; e != nil {
		e.value = v
		c.get(key)
		return
	}
	if len(c.entries) == c.max {
		c.remove(c.root.prev)
	}
	e := &entry{key: key, value: v}
	c.entries[key] = e
	c.pushFront(e)
}

func (c *cache) remove(e *entry) {
	e.unlink()
	delete(c.entries, e.key)
}

// clear removes all entries, so that nothing refers to the cache any more.
func (c *cache) clear() {
	for c.root.next != &c.root {
		c.remove(c.root.next)
	}
}

func round(i int) {
	const size = 20
	c := newCache(size)
	for j := range 100 {
		c.put(strconv.Itoa(j), &value{j})
		if first := c.get("0"); j < 2*size {
			live.Check(first != nil && first.v == 0, "entry in use")
		}
	}
	live.Churn()
	live.Check(len(c.entries) == size && c.get("0").v == 0, "size")
	live.Check(c.get("50") == nil && c.get("99").v == 99, "oldest entries")

	v := c.get("90")
	c.put("90", &value{i})
	n := 0
	for e := c.root.prev; e != &c.root; e = e.prev {
		n++
	}
	c.clear()
	live.Churn()
	live.Check(n == size && v.v == 90 && len(c.entries) == 0, "value after its entry")
}

func main() { live.Main("lru", round) }
