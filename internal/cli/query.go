package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Digillect/meister/internal/project"
	"github.com/Digillect/meister/internal/release"
	"github.com/spf13/pflag"
)

func (o *options) validateQuery(fs *pflag.FlagSet) error {
	if o.command == "targets" {
		if fs.NArg() != 0 {
			return fmt.Errorf("targets takes no positional arguments")
		}

		if fs.Changed("action") && o.action != "build" && o.action != "reuse" {
			return fmt.Errorf("expected --action build or reuse")
		}

		return nil
	}

	o.name = fs.Arg(0)
	if fs.NArg() != 1 || !project.ValidName(o.name) {
		return fmt.Errorf("expected one image name")
	}

	if fs.Changed("field") && o.field == "" {
		return fmt.Errorf("expected a non-empty --field")
	}

	if o.field == "" && fs.Changed("format") && o.format == "text" {
		return fmt.Errorf("text output requires --field")
	}

	return nil
}

func (o options) query() ([]byte, error) {
	plan, err := release.LoadPlan(o.plan)
	if err != nil {
		return nil, err
	}

	if o.command == "targets" {
		names := make([]string, 0, len(plan.Images))
		for name, image := range plan.Images {
			if o.action == "" || image.Action == o.action {
				names = append(names, name)
			}
		}

		slices.Sort(names)

		if o.format == "json" {
			return encodeJSON(names)
		}

		var out strings.Builder
		for _, name := range names {
			out.WriteString(name)
			out.WriteByte('\n')
		}

		return []byte(out.String()), nil
	}

	image, ok := plan.Images[o.name]
	if !ok {
		return nil, fmt.Errorf("unknown image %q", o.name)
	}

	if o.field == "" {
		return encodeJSON(image)
	}

	value, err := imageField(image, o.field)
	if err != nil {
		return nil, fmt.Errorf("image %q: %w", o.name, err)
	}

	if o.format == "json" {
		return encodeJSON(value)
	}

	switch value.(type) {
	case string, bool, json.Number:
		return []byte(fmt.Sprintln(value)), nil
	default:
		return nil, fmt.Errorf("field %q requires --format json", o.field)
	}
}

func imageField(image release.Target, path string) (any, error) {
	fields := map[string]any{"target": image.Target, "action": image.Action, "metadata": image.Metadata}
	if image.Digest != "" {
		fields["digest"] = image.Digest
	}

	var value any = fields

	for {
		var key strings.Builder

		i := 0
		for ; i < len(path) && path[i] != '.'; i++ {
			if path[i] == '\\' {
				i++
				if i == len(path) || path[i] != '.' && path[i] != '\\' {
					return nil, fmt.Errorf("invalid --field escape")
				}
			}

			key.WriteByte(path[i])
		}

		if key.Len() == 0 {
			return nil, fmt.Errorf("empty --field segment")
		}

		obj, _ := value.(map[string]any)

		next, ok := obj[key.String()]
		if !ok {
			return nil, fmt.Errorf("missing field %q", key.String())
		}

		if i == len(path) {
			return next, nil
		}

		value = next
		path = path[i+1:]
	}
}
