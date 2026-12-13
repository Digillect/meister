package release

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
)

const (
	versionLabel  = "org.opencontainers.image.version"
	revisionLabel = "org.opencontainers.image.revision"
)

type bakeTemplate struct {
	Defaults *bakeOptions           `json:"defaults,omitempty"`
	Images   map[string]bakeOptions `json:"images,omitzero"`
}

type bakeOptions struct {
	Context    string            `json:"context,omitempty"`
	Dockerfile string            `json:"dockerfile,omitempty"`
	Target     string            `json:"target,omitempty"`
	Args       map[string]string `json:"args,omitzero"`
	Labels     map[string]string `json:"labels,omitzero"`
}

func (tpl bakeTemplate) validate(p Plan) error {
	if tpl.Defaults != nil {
		if err := tpl.Defaults.validate(); err != nil {
			return err
		}
	}

	for name, opts := range tpl.Images {
		if _, ok := p.Images[name]; !ok {
			return fmt.Errorf("unknown template image %q", name)
		}

		if err := opts.validate(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}

	return nil
}

func (opts bakeOptions) validate() error {
	for _, fields := range []map[string]string{opts.Args, opts.Labels} {
		for key := range fields {
			if key == "" || strings.ContainsAny(key, "{}") {
				return fmt.Errorf("expected literal Bake key, got %q", key)
			}
		}
	}

	for key := range opts.Labels {
		switch key {
		case versionLabel, revisionLabel, "io.digillect.meister.component", "io.digillect.meister.image":
			return fmt.Errorf("protected Bake label %q", key)
		}
	}

	return nil
}

func (tpl bakeTemplate) render(name string, metadata map[string]any) (bakeOptions, error) {
	base, opts := cmp.Or(tpl.Defaults, &bakeOptions{}), tpl.Images[name]
	opts.Context = cmp.Or(opts.Context, base.Context, ".")
	opts.Dockerfile = cmp.Or(opts.Dockerfile, base.Dockerfile, "Dockerfile")
	opts.Target = cmp.Or(opts.Target, base.Target)

	for _, field := range []*string{&opts.Context, &opts.Dockerfile, &opts.Target} {
		value, err := expandBake(*field, name, metadata)
		if err != nil {
			return bakeOptions{}, err
		}

		*field = value
	}

	if opts.Context == "" || opts.Dockerfile == "" {
		return bakeOptions{}, errors.New("empty context or dockerfile")
	}

	merge := func(defaults, overrides map[string]string) (map[string]string, error) {
		fields := map[string]string{}
		maps.Copy(fields, defaults)
		maps.Copy(fields, overrides)

		for key, raw := range fields {
			value, err := expandBake(raw, name, metadata)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}

			fields[key] = value
		}

		return fields, nil
	}

	args, err := merge(base.Args, opts.Args)
	if err != nil {
		return bakeOptions{}, err
	}

	opts.Args = args
	opts.Labels, err = merge(base.Labels, opts.Labels)

	return opts, err
}

// Expand once, never interpreting a replacement as another template. Bake
// parses JSON strings as HCL templates, so quote its two introducers too.
var bakeLiteral = strings.NewReplacer("${", "$${", "%{", "%%{")

func expandBake(raw, name string, metadata map[string]any) (string, error) {
	var out strings.Builder

	for {
		prefix, rest, found := strings.Cut(raw, "{{")
		if strings.Contains(prefix, "}}") {
			return "", errors.New("unexpected }} in template")
		}

		out.WriteString(prefix)

		if !found {
			return bakeLiteral.Replace(out.String()), nil
		}

		key, tail, closed := strings.Cut(rest, "}}")
		if !closed {
			return "", errors.New("unclosed Bake placeholder")
		}

		raw = tail

		if key == "image" {
			out.WriteString(name)
			continue
		}

		path, ok := strings.CutPrefix(key, "metadata.")
		if !ok || path == "" {
			return "", fmt.Errorf("unknown Bake placeholder %q", key)
		}

		var value any = metadata
		for part := range strings.SplitSeq(path, ".") {
			obj, _ := value.(map[string]any)
			value = obj[part]
		}

		switch value.(type) {
		case string, json.Number, bool:
			fmt.Fprint(&out, value)
		default:
			return "", fmt.Errorf("%s: expected a string, number or boolean", key)
		}
	}
}
