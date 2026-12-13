package release

import (
	"fmt"
	"os"
	"strings"

	"github.com/Digillect/meister/internal/oci"
	"github.com/Digillect/meister/internal/project"
	"golang.org/x/sys/unix"
)

type Source struct {
	Commit string
	Ref    string `yaml:"ref,omitempty"`
}

type Component struct {
	Version string
	Images  map[string]Image
}

type Manifest struct {
	Schema      int
	Application string
	Release     Source
	Registry    string
	Platform    string
	Components  map[string]Component
}

func (r Run) Collect(dir, application, ref string) (Manifest, error) {
	var out Manifest
	if !project.ValidName(application) {
		return out, fmt.Errorf("expected application identifier")
	}

	if e := oci.Validate(r.Registry); e != nil {
		return out, e
	}

	// Enumerate and read relative to the very same directory, even if its
	// path contains symlinks followed by .. or an ancestor is renamed.
	root, e := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if e != nil {
		return out, e
	}
	defer func() { _ = root.Close() }()

	files, e := root.ReadDir(-1)
	if e != nil {
		return out, e
	}

	components := map[string]Component{}

	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || r.Snapshot.Components[name] == nil {
			return out, fmt.Errorf("unexpected result %q", f.Name())
		}

		var result Result
		if e = readAt(int(root.Fd()), f.Name(), &result); e != nil {
			return out, e
		}

		h, e := r.header(name)
		if e != nil {
			return out, e
		}

		if result.Header != h {
			return out, fmt.Errorf("%s: result does not match this run", name)
		}

		images := r.Snapshot.Components[name].Images
		if len(result.Images) != len(images) {
			return out, fmt.Errorf("%s: unexpected image set", name)
		}

		for k := range images {
			img := result.Images[k]

			validOrigin := img.Origin == "reuse" ||
				(img.Origin == "build" && img.OriginCommit == h.Commit)
			if !validOrigin || !oci.ValidDigest(img.Digest) ||
				!project.ValidCommit(img.OriginCommit) {
				return out, fmt.Errorf("%s/%s: missing or invalid image result", name, k)
			}
		}

		components[name] = Component{h.Version, result.Images}
	}

	for name := range r.Snapshot.Components {
		if _, ok := components[name]; !ok {
			return out, fmt.Errorf("%s: missing result", name)
		}
	}

	return Manifest{
		1,
		application,
		Source{r.Snapshot.Commit, ref},
		r.Registry,
		project.Platform,
		components,
	}, nil
}
