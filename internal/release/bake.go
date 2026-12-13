package release

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Digillect/meister/internal/oci"
)

type BakeConfig struct {
	Group  map[string]bakeGroup  `json:"group"`
	Target map[string]bakeTarget `json:"target"`
}

type bakeGroup struct {
	Targets []string `json:"targets"`
}

type bakeTarget struct {
	bakeOptions
	Tags      []string `json:"tags"`
	Platforms []string `json:"platforms"`
}

func (p Plan) GenerateBake(path string) (BakeConfig, error) {
	if path == "" {
		return BakeConfig{}, errors.New("--template is required")
	}

	var tpl bakeTemplate
	if err := read(path, &tpl); err != nil {
		return BakeConfig{}, err
	}

	if err := tpl.validate(p); err != nil {
		return BakeConfig{}, err
	}

	targets := map[string]bakeTarget{}

	for name, image := range p.Images {
		if image.Action != "build" {
			continue
		}

		opts, err := tpl.render(name, image.Metadata)
		if err != nil {
			return BakeConfig{}, fmt.Errorf("%s: %w", name, err)
		}

		opts.Labels[versionLabel] = p.Version
		opts.Labels[revisionLabel] = p.Commit
		targets[name] = bakeTarget{opts, []string{image.Target}, []string{p.Platform}}
	}

	names := slices.AppendSeq([]string{}, maps.Keys(targets))
	slices.Sort(names)

	return BakeConfig{
		Group:  map[string]bakeGroup{"default": {Targets: names}},
		Target: targets,
	}, nil
}

func (p Plan) ExtractBake(path string) (map[string]string, error) {
	var metadata map[string]any
	if path != "" {
		if err := read(path, &metadata); err != nil {
			return nil, err
		}

		if metadata == nil {
			return nil, errors.New("expected Bake metadata object")
		}
	}

	built := map[string]string{}

	for name, image := range p.Images {
		if image.Action != "build" {
			continue
		}

		if path == "" {
			return nil, errors.New("--metadata is required for builds")
		}

		fields, _ := metadata[name].(map[string]any)

		digest, _ := fields["containerimage.digest"].(string)
		if !oci.ValidDigest(digest) {
			return nil, fmt.Errorf("%s: missing or invalid containerimage.digest", name)
		}

		built[name] = digest
		delete(metadata, name)
	}

	for key := range metadata {
		// Buildx reserves dotted keys, which cannot be Meister image names.
		if !strings.HasPrefix(key, "buildx.build.") {
			return nil, fmt.Errorf("unexpected Bake target %q", key)
		}
	}

	return built, nil
}
