package release

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/Digillect/meister/internal/oci"
	"golang.org/x/sync/errgroup"
)

// Each worker owns one slot. Publish the map only after every image succeeds.
func inspect[T any](
	ctx context.Context,
	r Run,
	h Header,
	check func(context.Context, string) (T, error),
) (map[string]T, error) {
	names := slices.Sorted(maps.Keys(r.Snapshot.Components[h.Component].Images))
	values := make([]T, len(names))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(max(1, r.Jobs))

	for i, name := range names {
		g.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()

			v, e := check(ctx, name)
			if e != nil {
				return fmt.Errorf("%s/%s: %w", h.Component, name, e)
			}

			values[i] = v

			return nil
		})
	}

	if e := g.Wait(); e != nil {
		return nil, e
	}

	out := map[string]T{}
	for i, k := range names {
		out[k] = values[i]
	}

	return out, nil
}

func (h Header) expected() oci.Expected {
	return oci.Expected{Component: h.Component, Commit: h.Commit, Version: h.Version}
}

func (r Run) Plans(ctx context.Context, names []string) (map[string]Plan, error) {
	plans := map[string]Plan{}

	for _, n := range names {
		h, e := r.header(n)
		if e != nil {
			return nil, e
		}

		plans[n] = Plan{Header: h}
	}

	reg, e := oci.Open(ctx, r.Registry)
	if e != nil {
		return nil, e
	}

	for _, n := range names {
		p := plans[n]

		p.Images, e = inspect(
			ctx,
			r,
			p.Header,
			func(ctx context.Context, k string) (Target, error) {
				t := Target{Target: p.target(k), Metadata: r.Snapshot.Components[n].Images[k]}

				repo, e := reg.Repo(ctx, n, k)
				if e != nil {
					return t, e
				}

				hash, _, e := repo.Inspect(ctx, p.Version, p.expected(), k, false)
				if oci.IsMissing(e) {
					t.Action = "build"
					return t, nil
				}

				if e != nil {
					return t, e
				}

				t.Action = "reuse"
				t.Digest = hash

				return t, nil
			},
		)
		if e != nil {
			return nil, e
		}

		plans[n] = p
	}

	return plans, nil
}

func (r Run) validate(p Plan, built map[string]string) error {
	h, e := r.header(p.Component)
	if e != nil {
		return e
	}

	if h != p.Header {
		return fmt.Errorf("%s: plan does not match this run", p.Component)
	}

	images := r.Snapshot.Components[h.Component].Images
	if len(p.Images) != len(images) {
		return fmt.Errorf("%s: wrong image set", h.Component)
	}

	count := 0

	for k, m := range images {
		t := p.Images[k]
		if t.Target != h.target(k) || !reflect.DeepEqual(m, t.Metadata) {
			return fmt.Errorf("%s/%s: wrong target or metadata", h.Component, k)
		}

		switch t.Action {
		case "build":
			count++

			if t.Digest != "" || !oci.ValidDigest(built[k]) {
				return fmt.Errorf("%s/%s: expected digest only in built file", h.Component, k)
			}
		case "reuse":
			if !oci.ValidDigest(t.Digest) {
				return fmt.Errorf("%s/%s: missing reuse digest", h.Component, k)
			}
		default:
			return fmt.Errorf("%s/%s: invalid action", h.Component, k)
		}
	}

	if len(built) != count {
		return fmt.Errorf("%s: unexpected built image", h.Component)
	}

	return nil
}

func (r Run) Verify(ctx context.Context, planPath, builtPath string) (Result, error) {
	p, e := loadPlan(planPath)
	if e != nil {
		return Result{}, e
	}

	built := map[string]string{}
	if builtPath != "" {
		if e = read(builtPath, &built); e != nil {
			return Result{}, e
		}

		if built == nil {
			return Result{}, errors.New("built must be an object")
		}
	}

	if e = r.validate(p, built); e != nil {
		return Result{}, e
	}

	reg, e := oci.Open(ctx, r.Registry)
	if e != nil {
		return Result{}, e
	}

	images, e := inspect(ctx, r, p.Header, func(ctx context.Context, k string) (Image, error) {
		t := p.Images[k]
		fresh := t.Action == "build"

		ref := t.Digest
		if fresh {
			ref = built[k]
		}

		repo, e := reg.Repo(ctx, p.Component, k)
		if e != nil {
			return Image{}, e
		}

		hash, rev, e := repo.Inspect(ctx, ref, p.expected(), k, fresh)

		return Image{hash, t.Action, rev}, e
	})
	if e != nil {
		return Result{}, e
	}

	return Result{p.Header, images}, nil
}
