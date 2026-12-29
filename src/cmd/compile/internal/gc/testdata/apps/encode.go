// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type person struct {
	Name    string            `json:"name"`
	Age     int               `json:"age,omitempty"`
	Address *address          `json:"address,omitempty"`
	Tags    []string          `json:"tags"`
	Extra   map[string]string `json:"extra,omitempty"`
}

type address struct {
	Street string `json:"street"`
	City   string `json:"city"`
}

// document turns nested values into JSON and back.
func document(w io.Writer, n int) error {
	in := person{
		Name:    "Ada",
		Age:     30 + n,
		Address: &address{"12 Main Street", "London"},
		Tags:    []string{"math", "engines"},
		Extra:   map[string]string{"born": "1815", "title": "Countess"},
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var out person
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s\n%s, %d, %s, %q, %s\n", data, out.Name, out.Age, out.Address.City, out.Tags, out.Extra["title"])

	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal([]byte(`{"name":"Bob","age":"old"}`), &out); !errors.As(err, &typeErr) {
		return fmt.Errorf("unexpected error for a wrong type: %v", err)
	}
	_, err = fmt.Fprintln(w, typeErr.Field, typeErr.Value, typeErr.Offset)
	return err
}

const events = `{"kind":"add","value":3}
{"kind":"add","value":4.5}
{"kind":"note","value":["x",null,true]}
{"kind":"add",`

// stream reads values one by one until the input breaks off, and writes others.
func stream(w io.Writer, n int) error {
	dec, enc := json.NewDecoder(strings.NewReader(events)), json.NewEncoder(w)
	enc.SetIndent("", " ")
	sum := float64(n)
	for {
		var event struct {
			Kind  string `json:"kind"`
			Value any    `json:"value"`
		}
		err := dec.Decode(&event)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return enc.Encode(map[string]any{"sum": sum, "complete": false})
		}
		if err != nil {
			return err
		}
		switch v := event.Value.(type) {
		case float64:
			sum += v
		case []any:
			if err := enc.Encode(v); err != nil {
				return err
			}
		}
	}
}

// compress makes data smaller and restores it.
func compress(w io.Writer, n int) error {
	text := strings.Repeat(article, 1+n%3)
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	zw.Name = "article.txt"
	if _, err := io.WriteString(zw, text); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	size := packed.Len()

	zr, err := gzip.NewReader(&packed)
	if err != nil {
		return err
	}
	defer zr.Close()
	data, err := io.ReadAll(zr)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, zr.Name, len(data), size < len(data), string(data) == text)
	return err
}

// digest signs a message, encodes the result and checks it.
func digest(w io.Writer, n int) error {
	message := fmt.Appendf(nil, "message %d", n)
	sum := sha256.Sum256(message)
	fmt.Fprintln(w, hex.EncodeToString(sum[:]))

	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(message)
	token := base64.URLEncoding.EncodeToString(mac.Sum(nil))
	signature, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return err
	}
	mac.Reset()
	mac.Write(message)
	fmt.Fprintln(w, token, hmac.Equal(signature, mac.Sum(nil)))

	_, err = base64.StdEncoding.DecodeString("not base64!")
	_, err = fmt.Fprintln(w, err)
	return err
}
