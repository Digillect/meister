package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
	"go.yaml.in/yaml/v3"
)

var (
	ident      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	variable   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	number     = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	yamlNumber = regexp.MustCompile(
		`(?i)^[-+]?(0x[0-9a-f]+|0o[0-7]+|0b[01]+|(\.[0-9]+|[0-9]+(\.[0-9]*)?)(e[-+]?[0-9]+)?)$`,
	)
)

type (
	metadata = map[string]any
	inputs   struct {
		Inputs    []string `json:"inputs"`
		Variables []string `json:"variables"`
	}
)

func ValidName(s string) bool { return ident.MatchString(s) }

type Definition struct {
	Schema  int                 `json:"schema"`
	Name    string              `json:"name"`
	Version inputs              `json:"version"`
	Images  map[string]metadata `json:"images"`
}

func canonical(v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}

	return jcs.Transform(b)
}

// Keep the decimal value seen by packagers identical to the JCS hash input.
func canonicalNumber(raw string) (json.Number, bool) {
	f, err := json.Number(raw).Float64()
	if err != nil || (math.Trunc(f) == f && math.Abs(f) >= 1<<53) {
		return "", false
	}

	text, err := jcs.NumberToJSON(f)
	if err != nil {
		return "", false
	}

	original, ok := new(big.Rat).SetString(raw)

	canonical, valid := new(big.Rat).SetString(text)
	if !ok || !valid || original.Cmp(canonical) != 0 {
		return "", false
	}

	return json.Number(text), true
}

// ValidMetadataNumbers applies the declaration's precision rules to JSON
// metadata decoded with UseNumber, including values nested in arrays.
func ValidMetadataNumbers(value any) bool {
	switch v := value.(type) {
	case json.Number:
		_, ok := canonicalNumber(v.String())
		return ok
	case map[string]any:
		for _, item := range v {
			if !ValidMetadataNumbers(item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !ValidMetadataNumbers(item) {
				return false
			}
		}
	}

	return true
}

// Walk nodes before decoding: YAML merge keys, aliases and implicit coercions
// would otherwise change the set or type of inputs silently.
func value(n *yaml.Node) (any, error) {
	invalid := fmt.Errorf("unsupported YAML value at line %d", n.Line)
	if n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return nil, invalid
	}

	switch n.ShortTag() {
	case "!!map":
		m := metadata{}

		for i := 0; i < len(n.Content); i += 2 {
			k, e := value(n.Content[i])

			s, ok := k.(string)
			if e != nil || !ok {
				return nil, invalid
			}

			if _, ok = m[s]; ok {
				return nil, fmt.Errorf("duplicate key at line %d", n.Content[i].Line)
			}

			m[s], e = value(n.Content[i+1])
			if e != nil {
				return nil, e
			}
		}

		return m, nil
	case "!!seq":
		a := []any{}

		for _, c := range n.Content {
			v, e := value(c)
			if e != nil {
				return nil, e
			}

			a = append(a, v)
		}

		return a, nil
	case "!!str":
		// YAML can fall back to a plain string on integer or float overflow.
		// Require quotes for such strings instead of silently changing types.
		plain := n.Style == 0 && !strings.HasPrefix(n.Value, "_")
		if plain && yamlNumber.MatchString(strings.ReplaceAll(n.Value, "_", "")) {
			return nil, invalid
		}

		return n.Value, nil
	case "!!bool":
		if n.Value == "true" || n.Value == "false" {
			return n.Value == "true", nil
		}
	case "!!null":
		if n.Value == "null" {
			return nil, nil
		}
	case "!!int", "!!float":
		if number.MatchString(n.Value) {
			if x, ok := canonicalNumber(n.Value); ok {
				return x, nil
			}
		}
	}

	return nil, invalid
}

func parseDefinition(b []byte, dir string, files []entry) (Definition, error) {
	d := Definition{Version: inputs{[]string{}, []string{}}}
	bad := errors.New("invalid schema 1 declaration")
	dec := yaml.NewDecoder(bytes.NewReader(b))

	var doc yaml.Node
	if !utf8.Valid(b) || dec.Decode(&doc) != nil || len(doc.Content) != 1 ||
		dec.Decode(new(yaml.Node)) != io.EOF {
		return d, errors.New("expected one YAML document")
	}

	// Metadata numbers may be normalized, but schema is a YAML integer.
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return d, bad
	}

	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "schema" && root.Content[i+1].ShortTag() != "!!int" {
			return d, errors.New("schema must be an integer")
		}
	}

	v, e := value(root)
	if e != nil {
		return d, e
	}

	m, ok := v.(metadata)
	if !ok {
		return d, bad
	}

	for k := range m {
		if k != "name" && k != "schema" && k != "version" && k != "images" {
			return d, fmt.Errorf("unknown field %q", k)
		}
	}

	if ver, exists := m["version"]; exists {
		obj, ok := ver.(metadata)
		if !ok {
			return d, bad
		}

		for k, a := range obj {
			if k != "inputs" && k != "variables" {
				return d, fmt.Errorf("unknown version field %q", k)
			}

			list, ok := a.([]any)
			if !ok {
				return d, bad
			}

			for _, item := range list {
				if _, ok := item.(string); !ok {
					return d, bad
				}
			}
		}
	}

	raw, e := json.Marshal(m)
	if e != nil {
		return d, bad
	}

	jd := json.NewDecoder(bytes.NewReader(raw))
	jd.UseNumber()

	if jd.Decode(&d) != nil || d.Schema != 1 || !ident.MatchString(d.Name) || len(d.Images) == 0 {
		return d, bad
	}

	if len(d.Name)+len(".json") > 255 {
		return d, errors.New("component result filename exceeds 255 bytes")
	}

	for name, data := range d.Images {
		if !ident.MatchString(name) || data == nil {
			return d, fmt.Errorf("invalid image %q", name)
		}
	}

	for i, p := range d.Version.Inputs {
		if p == "" || path.IsAbs(p) || strings.ContainsRune(p, 0) {
			return d, fmt.Errorf("invalid input %q", p)
		}

		clean, err := resolveInput(dir, p, files)
		if err != nil {
			return d, err
		}

		d.Version.Inputs[i] = clean
	}

	for _, s := range d.Version.Variables {
		if !variable.MatchString(s) {
			return d, fmt.Errorf("invalid variable %q", s)
		}
	}

	for _, list := range [][]string{d.Version.Inputs, d.Version.Variables} {
		slices.Sort(list)

		for i := 1; i < len(list); i++ {
			if list[i] == list[i-1] {
				return d, fmt.Errorf("duplicate input %q", list[i])
			}
		}
	}

	return d, nil
}
