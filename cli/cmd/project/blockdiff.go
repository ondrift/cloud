package project

// blockdiff.go: two Driftfiles compared block by block.
//
// A block is named by the address `drift plan` prints for what it declares
// ("function GET /x", "nosql orders", "site /docs"), and a setting of the slice
// by its key ("limits.timeout", "label team"). The comparison reads the text and
// evaluates nothing, so it needs no variable, no file beside the Driftfile and
// no platform. Two blocks are the same when their attributes and inner blocks
// are: comments, blank lines, indentation and the order of attributes are not a
// change.
//
// The cases of testdata/blockdiff say what the comparison answers: two
// Driftfiles and the changes between them.

import (
	"bytes"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// The ways a block can differ between two files.
const (
	blockAdded   = "added"
	blockRemoved = "removed"
	blockChanged = "changed"
)

// blockChange is one block that differs between two files.
type blockChange struct {
	Block  string `json:"block"`
	Change string `json:"change"`
}

// fileBlock is one block of a file: form is what it says, which is what is
// compared, and text is how the file writes it, which is what is shown.
type fileBlock struct{ form, text string }

// fileBlocks is a file's blocks by name.
type fileBlocks map[string]fileBlock

// diffBlocks lists the blocks of to that differ from those of from, by name.
func diffBlocks(from, to fileBlocks) []blockChange {
	out := []blockChange{}
	for name, was := range from {
		is, held := to[name]
		switch {
		case !held:
			out = append(out, blockChange{name, blockRemoved})
		case is.form != was.form:
			out = append(out, blockChange{name, blockChanged})
		}
	}
	for name := range to {
		if _, held := from[name]; !held {
			out = append(out, blockChange{name, blockAdded})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Block < out[j].Block })
	return out
}

// sameBlock reports whether a and b say the same of the block name, which
// includes both not having it.
func sameBlock(a, b fileBlocks, name string) bool {
	x, inA := a[name]
	y, inB := b[name]
	return inA == inB && x.form == y.form
}

// readBlocks reads the blocks of a Driftfile.
func readBlocks(data []byte) (fileBlocks, error) {
	file, diags := hclsyntax.ParseConfig(data, driftfileName, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, diagError(diags)
	}
	r := blockReader{src: data, out: fileBlocks{}}
	r.root(file.Body.(*hclsyntax.Body))
	return r.out, nil
}

type blockReader struct {
	src []byte
	out fileBlocks
}

// add records what the file says under a name. A name written twice holds both.
func (r *blockReader) add(name, form, text string) {
	if was, ok := r.out[name]; ok {
		form, text = was.form+"\x00"+form, was.text+"\n"+text
	}
	r.out[name] = fileBlock{form, text}
}

// slice returns the text of a range from the start of its first line, with that
// line's indentation taken off every line.
func (r *blockReader) slice(rng hcl.Range) string {
	start := bytes.LastIndexByte(r.src[:rng.Start.Byte], '\n') + 1
	indent := r.src[start:]
	indent = indent[:len(indent)-len(bytes.TrimLeft(indent, " \t"))]
	lines := strings.Split(string(r.src[start:rng.End.Byte]), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, string(indent))
	}
	return strings.Join(lines, "\n")
}

func (r *blockReader) raw(rng hcl.Range) []byte { return r.src[rng.Start.Byte:rng.End.Byte] }

// attr records one attribute as the block name.
func (r *blockReader) attr(name string, a *hclsyntax.Attribute) {
	r.add(name, canonical(r.raw(a.Expr.Range())), r.slice(a.SrcRange))
}

// block records a whole block under name, leaving out the inner blocks of the
// types in apart. extra is said of it besides.
func (r *blockReader) block(name, extra string, b *hclsyntax.Block, apart ...string) {
	r.add(name, extra+r.form(b.Body, apart...), r.slice(b.Range()))
}

// form is what a body says: its attributes by name, then its inner blocks by
// type and label.
func (r *blockReader) form(body *hclsyntax.Body, apart ...string) string {
	var parts []string
	for _, a := range body.Attributes {
		parts = append(parts, a.Name+"="+canonical(r.raw(a.Expr.Range())))
	}
	sort.Strings(parts)
	var inner []string
next:
	for _, b := range body.Blocks {
		for _, t := range apart {
			if b.Type == t {
				continue next
			}
		}
		inner = append(inner, blockName(b)+"{"+r.form(b.Body)+"}")
	}
	sort.Strings(inner)
	return strings.Join(append(parts, inner...), "\x00")
}

// canonical is an expression's tokens without its comments and layout. Inside
// braces a new line separates two items as a comma does.
func canonical(src []byte) string {
	tokens, _ := hclsyntax.LexExpression(src, driftfileName, hcl.InitialPos)
	var out, open []string
	last := func() string {
		if len(out) == 0 {
			return ""
		}
		return out[len(out)-1]
	}
	comma := func() {
		switch last() {
		case "", ",", "{", "[", "(":
		default:
			out = append(out, ",")
		}
	}
	for _, t := range tokens {
		text := string(t.Bytes)
		switch t.Type {
		case hclsyntax.TokenEOF:
			continue
		case hclsyntax.TokenNewline, hclsyntax.TokenComment:
			// A line comment holds the new line that ends it.
			if strings.HasSuffix(text, "\n") && len(open) > 0 && open[len(open)-1] == "{" {
				comma()
			}
			continue
		case hclsyntax.TokenComma:
			comma()
			continue
		case hclsyntax.TokenOBrace, hclsyntax.TokenOBrack, hclsyntax.TokenOParen:
			open = append(open, text)
		case hclsyntax.TokenCBrace, hclsyntax.TokenCBrack, hclsyntax.TokenCParen:
			if last() == "," {
				out = out[:len(out)-1]
			}
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
		out = append(out, text)
	}
	return strings.Join(out, "\x01")
}

// blockName is a block's type and labels.
func blockName(b *hclsyntax.Block) string {
	return strings.Join(append([]string{b.Type}, b.Labels...), " ")
}

// literalString is an expression that is a string as written.
func literalString(expr hclsyntax.Expression) (string, bool) {
	v, diags := expr.Value(nil)
	if diags.HasErrors() || v.IsNull() || !v.Type().Equals(cty.String) {
		return "", false
	}
	return v.AsString(), true
}

// list records each item of a list of strings as a block of its own, named by
// name. A list that is empty, or not written as strings, is one block under key.
func (r *blockReader) list(key string, a *hclsyntax.Attribute, name func(string) string) {
	tuple, ok := a.Expr.(*hclsyntax.TupleConsExpr)
	if !ok || len(tuple.Exprs) == 0 {
		r.attr(key, a)
		return
	}
	items := make([]string, len(tuple.Exprs))
	for i, e := range tuple.Exprs {
		if items[i], ok = literalString(e); !ok {
			r.attr(key, a)
			return
		}
	}
	for i, e := range tuple.Exprs {
		n := name(items[i])
		r.add(n, "", r.slice(e.Range()))
	}
}

// object records each entry of a map of strings as a block of its own, named by
// name. A map that is empty, or not written as strings, is one block under key.
func (r *blockReader) object(key string, a *hclsyntax.Attribute, name func(k, v string) string) {
	obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr)
	if !ok || len(obj.Items) == 0 {
		r.attr(key, a)
		return
	}
	type entry struct {
		name, form string
		rng        hcl.Range
	}
	var entries []entry
	for _, item := range obj.Items {
		k, diags := item.KeyExpr.Value(nil)
		if diags.HasErrors() || k.IsNull() || !k.Type().Equals(cty.String) {
			r.attr(key, a)
			return
		}
		v, _ := literalString(item.ValueExpr)
		entries = append(entries, entry{
			name: name(k.AsString(), v), form: canonical(r.raw(item.ValueExpr.Range())),
			rng: hcl.RangeBetween(item.KeyExpr.Range(), item.ValueExpr.Range()),
		})
	}
	for _, e := range entries {
		r.add(e.name, e.form, r.slice(e.rng))
	}
}

// root records the blocks of the whole file.
func (r *blockReader) root(body *hclsyntax.Body) {
	for _, a := range body.Attributes {
		r.attr(a.Name, a)
	}
	for _, b := range body.Blocks {
		switch b.Type {
		case "slice":
			r.sliceBlock(b)
		case "atomic":
			for _, el := range b.Body.Blocks {
				r.backend(el)
			}
		case "backbone":
			for _, p := range b.Body.Blocks {
				r.store(p)
			}
		case "canvas":
			for _, s := range b.Body.Blocks {
				r.site(s)
			}
		case "edge":
			r.edge(b.Body)
		default:
			r.block(blockName(b), "", b)
		}
	}
}

func (r *blockReader) sliceBlock(b *hclsyntax.Block) {
	// The slice's name is the block's label: the settings inside are blocks of their own.
	r.add("slice", blockName(b), blockName(b))
	for _, a := range b.Body.Attributes {
		if a.Name == "labels" {
			r.object("labels", a, func(k, _ string) string { return "label " + k })
			continue
		}
		r.attr(a.Name, a)
	}
	for _, inner := range b.Body.Blocks {
		if inner.Type != "limits" {
			r.block(blockName(inner), "", inner)
			continue
		}
		for _, a := range inner.Body.Attributes {
			r.attr("limits."+a.Name, a)
		}
	}
}

func (r *blockReader) backend(b *hclsyntax.Block) {
	if b.Type != "backend" {
		r.block(blockName(b), "", b)
		return
	}
	// The backend's own block is its folder: each function and worker in it is a block of its own.
	text := []string{blockName(b)}
	for _, a := range b.Body.Attributes {
		text = append(text, "  "+r.slice(a.SrcRange))
	}
	sort.Strings(text[1:])
	r.add(blockName(b), r.form(b.Body, "function", "flow", "worker"), strings.Join(text, "\n"))
	for _, fn := range b.Body.Blocks {
		label := strings.Join(fn.Labels, " ")
		switch fn.Type {
		case "function", "flow":
			address := fn.Type + " " + label
			// A function that moves to another backend is a change to it.
			r.block(address, blockName(b)+"\x00", fn, "alert", "auth")
			for _, inner := range fn.Body.Blocks {
				switch inner.Type {
				case "alert":
					r.block(blockName(inner), address+"\x00", inner)
				case "auth":
					r.block(address+" key", "", inner)
				}
			}
		case "worker":
			r.block("worker "+label, blockName(b)+"\x00", fn)
		}
	}
}

func (r *blockReader) store(b *hclsyntax.Block) {
	if b.Type != "realtime" {
		r.block(blockName(b), "", b)
		return
	}
	for _, a := range b.Body.Attributes {
		r.list("realtime", a, func(c string) string { return "realtime " + c })
	}
}

func (r *blockReader) site(b *hclsyntax.Block) {
	if b.Type != "site" || len(b.Labels) != 1 {
		r.block(blockName(b), "", b)
		return
	}
	route := b.Labels[0]
	if route != "/" {
		if mounted, _, err := siteMount(Node{"path": route}); err == nil {
			route = mounted
		}
	}
	r.block("site "+route, "", b)
}

func (r *blockReader) edge(body *hclsyntax.Body) {
	lower := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	for _, a := range body.Attributes {
		switch a.Name {
		case "links":
			r.list("edge.links", a, func(s string) string { return "link " + lower(s) })
		case "allow":
			r.list("edge.allow", a, func(s string) string { return "allow " + canonicalCIDRs([]string{s})[0] })
		case "hosts":
			r.object("edge.hosts", a, func(host, to string) string {
				return "host " + frontedHost{Host: lower(host), Slice: strings.TrimSpace(to)}.String()
			})
		case "rate_limit":
			r.attr("limits.requests_per_minute", a)
		default:
			r.attr("edge."+a.Name, a)
		}
	}
	for _, b := range body.Blocks {
		switch {
		case b.Type == "domain" && len(b.Labels) == 1:
			r.block("domain "+lower(b.Labels[0]), "", b)
		case b.Type == "site_auth":
			r.siteAuth(b)
		default:
			r.block(blockName(b), "", b)
		}
	}
}

func (r *blockReader) siteAuth(b *hclsyntax.Block) {
	var rest []string
	for _, a := range b.Body.Attributes {
		if a.Name == "paths" {
			r.attr("site_auth paths", a)
			continue
		}
		rest = append(rest, a.Name+"="+canonical(r.raw(a.Expr.Range())))
	}
	sort.Strings(rest)
	r.add("site_auth", strings.Join(rest, "\x00"), r.slice(b.Range()))
	for _, u := range b.Body.Blocks {
		r.block("site_auth "+strings.Join(u.Labels, " "), "", u)
	}
}
