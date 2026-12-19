package yaml

import (
	"reflect"
	"strings"
	"testing"
)

func TestValues(t *testing.T) {
	cases := map[string]any{
		"a: 1\nb: -2.5\nc: true\nd: ~\ne:\nf: 'it''s'\ng: \"x\\ty\\u00e9\"\n": map[string]any{
			"a": 1, "b": -2.5, "c": true, "d": nil, "e": nil, "f": "it's", "g": "x\tyé"},
		"list:\n- a\n- b: 1\n  c: 2\n- - x\n  - y\n": map[string]any{
			"list": []any{"a", map[string]any{"b": 1, "c": 2}, []any{"x", "y"}}},
		"k: |\n  line1\n\n  line3\n   indented\nnext: >\n  folded\n  text\n\n  para\n": map[string]any{
			"k": "line1\n\nline3\n indented\n", "next": "folded text\npara\n"},
		"k: |+\n  keep\n\n\nz: |-\n  strip\n\n": map[string]any{"k": "keep\n\n\n", "z": "strip"},
		"f: {a: 1, b: [x, y, {c: d}], e: \"q, r\"}\ng: [ ]\nh: {}\n": map[string]any{
			"f": map[string]any{"a": 1, "b": []any{"x", "y", map[string]any{"c": "d"}}, "e": "q, r"},
			"g": []any{}, "h": map[string]any{}},
		"multi: {a: 1,\n  b: 2} # done\n": map[string]any{"multi": map[string]any{"a": 1, "b": 2}},
		"plain: hello world # comment\nurl: http://x.y/z\nq: \"a: b\"\n": map[string]any{
			"plain": "hello world", "url": "http://x.y/z", "q": "a: b"},
		"cont: first\n  second\nn: 3\n":        map[string]any{"cont": "first second", "n": 3},
		"dq: \"one\n  two\n\n  three\"\n":      map[string]any{"dq": "one two\nthree"},
		"---\n# c\nlit: |2\n    two\n  base\n": map[string]any{"lit": "  two\nbase\n"},
	}
	for in, want := range cases {
		var got any
		if err := Unmarshal([]byte(in), &got); err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q:\n got %#v\nwant %#v", in, got, want)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"a: 1\na: 2\n":            "line 2: the key \"a\" appears twice",
		"a: b: c\n":               "line 1: a value cannot contain",
		"a:\n\tb: 1\n":            "line 2: tabs",
		"a: &x 1\n":               "anchors",
		"a: [1, 2\n":              "not closed",
		"a: \"open\n":             "line 1: the quoted text is not closed",
		"a: 1\n  b: 2\n":          "line 2: unexpected indentation",
		"a: 1\n---\nb: 2\n":       "one document",
		"a: \"x\" y\n":            "after the closing quote",
		"a: {b: 1, b: 2}\n":       "appears twice",
		"  a: 1\n":                "left edge",
		"a: \"bad \\q escape\"\n": "unknown escape",
	}
	for in, want := range cases {
		var v any
		err := Unmarshal([]byte(in), &v)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
	if err := Unmarshal([]byte("# only a comment\n\n"), new(any)); err != ErrEmpty {
		t.Errorf("empty: %v", err)
	}
}

type inner struct {
	Name string   `yaml:"name"`
	Tags []string `yaml:"tags"`
}

type outer struct {
	Title  string            `yaml:"title"`
	Count  int               `yaml:"count"`
	Temp   *float64          `yaml:"temp"`
	On     bool              `yaml:"on"`
	Items  []inner           `yaml:"items"`
	Extra  map[string]any    `yaml:"extra"`
	Texts  map[string]string `yaml:"texts"`
	Ptr    *inner            `yaml:"ptr"`
	Hidden string            `yaml:"-"`
	Order  pairs             `yaml:"order"`
}

type pairs []string

func (p *pairs) UnmarshalYAML(n *Node) error {
	for i := 0; i < len(n.Content); i += 2 {
		*p = append(*p, n.Content[i].Value)
	}
	return nil
}

func TestStructs(t *testing.T) {
	in := `title: 42
count: 3
temp: 0.5
on: true
items:
  - name: a
    tags: [x, y]
  - {name: b}
extra: {n: 1, s: hi}
texts:
  sys: |-
    Be brief.
ptr:
  name: p
order: {z: 1, a: 2, m: 3}
`
	var o outer
	if err := Unmarshal([]byte(in), &o); err != nil {
		t.Fatal(err)
	}
	if o.Title != "42" || o.Count != 3 || o.Temp == nil || *o.Temp != 0.5 || !o.On || len(o.Items) != 2 ||
		o.Items[0].Tags[1] != "y" || o.Items[1].Name != "b" || o.Extra["n"] != 1 || o.Texts["sys"] != "Be brief." ||
		o.Ptr == nil || o.Ptr.Name != "p" || strings.Join(o.Order, "") != "zam" {
		t.Fatalf("decoded %+v", o)
	}
	bad := map[string]string{
		"titel: x\n":           "line 1: unknown key \"titel\"",
		"items:\n  - nme: a\n": "line 2: items[0]: unknown key \"nme\"",
		"count: many\n":        "count: expected a whole number",
		"on: yes please\n":     "on: expected true or false",
		"items: x\n":           "items: expected a list",
		"title: [a]\n":         "title: expected a single value",
		"hidden: x\n":          "unknown key \"hidden\"",
		"temp: \"0.5\"\n":      "temp: expected a number",
	}
	for in, want := range bad {
		var o outer
		err := Unmarshal([]byte(in), &o)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
}
