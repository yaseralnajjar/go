// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
)

const article = `The quick brown fox jumps over the lazy dog. The dog sleeps;
the fox does not. "Why," asks the dog, "does the fox jump at all?"

Nobody knows. A fox is a fox, and a dog is a dog.
See https://example.com/fox and http://example.org/dog?lazy=yes for more.
`

// words prints the words that an article uses most.
func words(w io.Writer, n int) error {
	counts := make(map[string]int)
	lines := bufio.NewScanner(strings.NewReader(article))
	for lines.Scan() {
		for _, field := range strings.Fields(lines.Text()) {
			if word := strings.ToLower(strings.Trim(field, `.,;?"`)); word != "" {
				counts[word]++
			}
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}

	type entry struct {
		word  string
		count int
	}
	var list []entry
	for word, count := range counts {
		list = append(list, entry{word, count})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].word < list[j].word
	})
	for _, e := range list[:5+n%5] {
		fmt.Fprintf(w, "%-6s %d\n", e.word, e.count)
	}
	return nil
}

const sales = `region,product,units,price
north,"nuts, mixed",12,1.50
south,bolts,7,0.25
north,bolts,100,0.20
west,screws,31,0.05
`

// table adds up a file with comma-separated values.
func table(w io.Writer, n int) error {
	records, err := csv.NewReader(strings.NewReader(sales)).ReadAll()
	if err != nil {
		return err
	}
	totals := make(map[string]float64)
	for _, r := range records[1:] {
		units, err := strconv.Atoi(r[2])
		if err != nil {
			return fmt.Errorf("units: %w", err)
		}
		price, err := strconv.ParseFloat(r[3], 64)
		if err != nil {
			return fmt.Errorf("price: %w", err)
		}
		totals[r[0]] += float64(units+n) * price
	}
	out := csv.NewWriter(w)
	for _, region := range []string{"north", "south", "west"} {
		if err := out.Write([]string{region, strconv.FormatFloat(totals[region], 'f', 2, 64)}); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

// build puts strings together in the usual ways.
func build(w io.Writer, n int) error {
	var b strings.Builder
	for i := range 10 {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(n * i))
	}

	var buf bytes.Buffer
	buf.WriteString("<ul>")
	for _, item := range strings.Split(b.String(), ", ") {
		buf.WriteString("<li>" + item + "</li>")
	}
	buf.WriteString("</ul>\n")
	page := strings.ReplaceAll(buf.String(), "<li>0</li>", "")
	if _, err := io.WriteString(w, page); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, strings.Join([]string{strings.Repeat("=", n%7), strings.ToUpper(page[:4])}, " "))
	return err
}

// numbers converts numbers to text and back.
func numbers(w io.Writer, n int) error {
	sum := 0
	for _, s := range []string{strconv.Itoa(n), "0x1f", "-12", "seven"} {
		x, err := strconv.ParseInt(s, 0, 64)
		if err != nil {
			fmt.Fprintln(w, "skipped:", err)
			continue
		}
		sum += int(x)
	}
	line := strconv.AppendInt(nil, int64(sum), 10)
	line = append(line, ' ')
	line = strconv.AppendQuote(line, "tab\t"+strconv.FormatBool(sum%2 == 0))
	line = append(line, '\n')
	_, err := w.Write(line)
	return err
}

// dates computes with points in time.
func dates(w io.Writer, n int) error {
	start, err := time.Parse(time.RFC3339, "2024-02-28T22:30:00Z")
	if err != nil {
		return err
	}
	berlin := time.FixedZone("CET", 60*60)
	for i := range 3 {
		t := start.AddDate(0, 0, n+i).In(berlin)
		fmt.Fprintln(w, t.Format("Mon, 02 Jan 2006 15:04 MST"), t.Sub(start).Round(time.Hour))
	}
	if _, err := time.Parse(time.DateOnly, "2024-02-31"); err != nil {
		fmt.Fprintln(w, err)
	}
	return nil
}

var link = regexp.MustCompile(`(https?)://([a-z.]+)(/\S*)?`)

// links finds and replaces text by a regular expression.
func links(w io.Writer, n int) error {
	for _, m := range link.FindAllStringSubmatch(article, -1) {
		fmt.Fprintf(w, "%s %s %q\n", m[1], m[2], m[3])
	}
	word, err := regexp.Compile(`\b[a-z]{` + strconv.Itoa(3+n%4) + `}\b`)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, word.ReplaceAllStringFunc(article[:60], strings.ToUpper)+"\n")
	return err
}

type order struct {
	Customer string
	Items    []item
}

type item struct {
	Name  string
	Units int
	Cents int
}

func (i item) Total() int { return i.Units * i.Cents }

var invoices = template.Must(template.New("invoice").Funcs(template.FuncMap{
	"money": func(cents int) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) },
}).Parse(`Dear {{.Customer}},
{{range $i, $item := .Items}}{{if $i}}
{{end}}{{printf "%-6s" $item.Name}} {{$item.Units}} x {{money $item.Cents}} = {{money $item.Total}}{{else}}nothing{{end}}
`))

// invoice fills in a template.
func invoice(w io.Writer, n int) error {
	return invoices.Execute(w, order{
		Customer: "customer " + strconv.Itoa(n),
		Items:    []item{{"nuts", 3, 150}, {"bolts", n, 25}},
	})
}
