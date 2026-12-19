package yaml

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// Unmarshaler is implemented by types that read their own node.
type Unmarshaler interface {
	UnmarshalYAML(n *Node) error
}

// Unmarshal parses data and stores it in v (a pointer). Struct fields are
// matched by their `yaml:"name"` tag (or lower-cased name; "-" skips);
// a key with no field is an error, so typos show up.
func Unmarshal(data []byte, v any) error {
	n, err := Parse(data)
	if err != nil {
		return err
	}
	return n.Decode(v)
}

// Decode stores the node in v, which must be a non-nil pointer.
func (n *Node) Decode(v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("yaml: Decode needs a non-nil pointer, got %T", v)
	}
	return decode(n, rv.Elem(), "")
}

// IsNull reports whether n is an empty or null value.
func (n *Node) IsNull() bool {
	if n == nil {
		return true
	}
	if n.Kind != ScalarNode || !n.Plain {
		return false
	}
	switch n.Value {
	case "", "~", "null", "Null", "NULL":
		return true
	}
	return false
}

var unmarshalerType = reflect.TypeFor[Unmarshaler]()

func describe(n *Node) string {
	switch n.Kind {
	case MappingNode:
		return "a mapping"
	case SequenceNode:
		return "a list"
	}
	return fmt.Sprintf("%q", n.Value)
}

func pathErr(n *Node, path, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	if path != "" {
		msg = path + ": " + msg
	}
	line := 0
	if n != nil {
		line = n.Line
	}
	return &Error{Line: line, Msg: msg}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func decode(n *Node, v reflect.Value, path string) error {
	if v.CanAddr() && v.Addr().Type().Implements(unmarshalerType) {
		if n.IsNull() {
			return nil
		}
		return v.Addr().Interface().(Unmarshaler).UnmarshalYAML(n)
	}
	switch v.Kind() {
	case reflect.Pointer:
		if n.IsNull() {
			v.SetZero()
			return nil
		}
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return decode(n, v.Elem(), path)
	case reflect.Interface:
		if v.NumMethod() != 0 {
			return pathErr(n, path, "cannot store a value in %s", v.Type())
		}
		a, err := toAny(n)
		if err != nil {
			return err
		}
		if a == nil {
			v.SetZero()
		} else {
			v.Set(reflect.ValueOf(a))
		}
		return nil
	case reflect.Struct:
		return decodeStruct(n, v, path)
	case reflect.Map:
		if n.IsNull() {
			return nil
		}
		if n.Kind != MappingNode {
			return pathErr(n, path, "expected a mapping, got %s", describe(n))
		}
		if v.Type().Key().Kind() != reflect.String {
			return pathErr(n, path, "only text keys are supported")
		}
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			if k.Kind != ScalarNode {
				return pathErr(k, path, "a key must be text")
			}
			e := reflect.New(v.Type().Elem()).Elem()
			if err := decode(val, e, join(path, k.Value)); err != nil {
				return err
			}
			v.SetMapIndex(reflect.ValueOf(k.Value).Convert(v.Type().Key()), e)
		}
		return nil
	case reflect.Slice:
		if n.IsNull() {
			v.SetZero()
			return nil
		}
		if n.Kind != SequenceNode {
			return pathErr(n, path, "expected a list, got %s", describe(n))
		}
		s := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
		for i, item := range n.Content {
			if err := decode(item, s.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		v.Set(s)
		return nil
	}
	// Scalars.
	if n.Kind != ScalarNode {
		return pathErr(n, path, "expected a single value, got %s", describe(n))
	}
	switch v.Kind() {
	case reflect.String:
		if n.IsNull() {
			v.SetString("")
		} else {
			v.SetString(n.Value)
		}
		return nil
	case reflect.Bool:
		b, ok := resolveBool(n)
		if !ok {
			return pathErr(n, path, "expected true or false, got %s", describe(n))
		}
		v.SetBool(b)
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i, ok := resolveInt(n)
		if !ok || v.OverflowInt(i) {
			return pathErr(n, path, "expected a whole number, got %s", describe(n))
		}
		v.SetInt(i)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		i, ok := resolveInt(n)
		if !ok || i < 0 || v.OverflowUint(uint64(i)) {
			return pathErr(n, path, "expected a whole number, got %s", describe(n))
		}
		v.SetUint(uint64(i))
		return nil
	case reflect.Float32, reflect.Float64:
		f, ok := resolveFloat(n)
		if !ok {
			return pathErr(n, path, "expected a number, got %s", describe(n))
		}
		v.SetFloat(f)
		return nil
	}
	return pathErr(n, path, "cannot store a value in %s", v.Type())
}

type fieldInfo struct {
	index []int
}

func structFields(t reflect.Type) map[string]fieldInfo {
	out := map[string]fieldInfo{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag, ok := f.Tag.Lookup("yaml"); ok {
			tag, _, _ = strings.Cut(tag, ",")
			if tag == "-" {
				continue
			}
			if tag != "" {
				name = tag
			}
		} else {
			name = strings.ToLower(name)
		}
		out[name] = fieldInfo{index: f.Index}
	}
	return out
}

func decodeStruct(n *Node, v reflect.Value, path string) error {
	if n.IsNull() {
		return nil
	}
	if n.Kind != MappingNode {
		return pathErr(n, path, "expected a mapping, got %s", describe(n))
	}
	fields := structFields(v.Type())
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, val := n.Content[i], n.Content[i+1]
		f, ok := fields[k.Value]
		if !ok {
			return pathErr(k, path, "unknown key %q", k.Value)
		}
		if err := decode(val, v.FieldByIndex(f.index), join(path, k.Value)); err != nil {
			return err
		}
	}
	return nil
}

func resolveBool(n *Node) (bool, bool) {
	if !n.Plain {
		return false, false
	}
	switch n.Value {
	case "true", "True", "TRUE":
		return true, true
	case "false", "False", "FALSE":
		return false, true
	}
	return false, false
}

func resolveInt(n *Node) (int64, bool) {
	if !n.Plain {
		return 0, false
	}
	s := strings.ReplaceAll(n.Value, "_", "")
	base := 10
	switch {
	case strings.HasPrefix(s, "0x"):
		s, base = s[2:], 16
	case strings.HasPrefix(s, "0o"):
		s, base = s[2:], 8
	}
	if d := strings.TrimLeft(s, "+-"); base == 10 && len(d) > 1 && d[0] == '0' {
		return 0, false // "08" is not a whole number in YAML 1.2
	}
	i, err := strconv.ParseInt(s, base, 64)
	return i, err == nil && s != ""
}

func resolveFloat(n *Node) (float64, bool) {
	if !n.Plain {
		return 0, false
	}
	switch strings.ToLower(n.Value) {
	case ".inf", "+.inf":
		return math.Inf(1), true
	case "-.inf":
		return math.Inf(-1), true
	case ".nan":
		return math.NaN(), true
	}
	if i, ok := resolveInt(n); ok {
		return float64(i), true
	}
	f, err := strconv.ParseFloat(n.Value, 64)
	return f, err == nil
}

// toAny turns a node into plain Go values: map[string]any, []any, string,
// bool, int, float64 or nil.
func toAny(n *Node) (any, error) {
	switch n.Kind {
	case MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != ScalarNode {
				return nil, pathErr(k, "", "a key must be text")
			}
			v, err := toAny(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			v, err := toAny(item)
			if err != nil {
				return nil, err
			}
			s = append(s, v)
		}
		return s, nil
	}
	if n.IsNull() {
		return nil, nil
	}
	if b, ok := resolveBool(n); ok {
		return b, nil
	}
	if i, ok := resolveInt(n); ok && i >= math.MinInt && i <= math.MaxInt {
		return int(i), nil
	}
	if n.Plain && looksFloat(n.Value) {
		if f, ok := resolveFloat(n); ok {
			return f, nil
		}
	}
	return n.Value, nil
}

// looksFloat accepts YAML's number forms, not words that ParseFloat also
// takes (like "infinity").
func looksFloat(s string) bool {
	if s == "" {
		return false
	}
	switch strings.ToLower(s) {
	case ".inf", "+.inf", "-.inf", ".nan":
		return true
	}
	digits := false
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			digits = true
		case strings.ContainsRune("+-.eE", c):
		default:
			return false
		}
	}
	return digits
}
