package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Digillect/meister/internal/project"
	"github.com/Digillect/meister/internal/release"
	"go.yaml.in/yaml/v3"
)

type summary struct {
	Name      string `json:"name"`
	Directory string `json:"directory"`
	Images    int    `json:"images"`
}

func selectResult[T any](items map[string]T, name string) any {
	if name != "" {
		return items[name]
	}

	return items
}

func encodeJSON(data any) ([]byte, error) {
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

func encodeManifest(manifest release.Manifest) ([]byte, error) {
	return yaml.Marshal(manifest)
}

func (o options) overview(names []string) ([]byte, error) {
	var text bytes.Buffer

	list := make([]summary, 0, len(names))
	definitions := map[string]project.Definition{}
	versions := map[string]string{}

	for _, name := range names {
		c := o.run.Snapshot.Components[name]

		switch o.command {
		case "components":
			list = append(list, summary{name, c.Dir, len(c.Images)})
			fmt.Fprintf(&text, "%s\t%s\t%d\n", name, c.Dir, len(c.Images))
		case "describe":
			definitions[name] = c.Definition
			if o.format == "text" {
				if err := describe(&text, c); err != nil {
					return nil, err
				}
			}
		case "version":
			version, err := c.VersionHash()
			if err != nil {
				return nil, err
			}

			versions[name] = version
			if o.name == "" {
				fmt.Fprintf(&text, "%s\t", name)
			}

			fmt.Fprintln(&text, version)
		}
	}

	if o.format == "text" {
		return text.Bytes(), nil
	}

	switch o.command {
	case "describe":
		return encodeJSON(selectResult(definitions, o.name))
	case "version":
		return encodeJSON(selectResult(versions, o.name))
	default:
		return encodeJSON(list)
	}
}

func describe(text *bytes.Buffer, c *project.Component) error {
	fmt.Fprintf(
		text,
		"%s (%s)\n  inputs: %q\n  variables: %q\n",
		c.Name,
		c.Dir,
		c.Version.Inputs,
		c.Version.Variables,
	)

	for _, image := range slices.Sorted(maps.Keys(c.Images)) {
		data, err := json.Marshal(c.Images[image])
		if err != nil {
			return err
		}

		fmt.Fprintf(text, "  %s: %s\n", image, data)
	}

	return nil
}
