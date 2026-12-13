package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Digillect/meister/internal/release"
)

func queryPlan(t *testing.T) release.Plan {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("PATH", "")
	t.Setenv("MEISTER_REGISTRY", "invalid")

	p := release.Plan{Header: release.Header{
		Schema: 1, Component: "backend", Commit: strings.Repeat("a", 40),
		Version: strings.Repeat("b", 64), Registry: "registry.example.org/team", Platform: "linux/amd64",
	}, Images: map[string]release.Target{}}

	for _, name := range []string{"worker", "api", "reports"} {
		p.Images[name] = release.Target{
			Action: "build", Target: p.Registry + "/backend/" + name + ":" + p.Version,
			Metadata: map[string]any{
				"assembly": "Example.Api", "args": []any{"one"}, "optional": nil,
				"config": map[string]any{"a.b": true, `a\b`: 1.25}, "literal": "$(exit 1); $HOME",
			},
		}
	}

	p.Images["worker"] = release.Target{
		Action: "reuse", Digest: "sha256:" + strings.Repeat("c", 64),
		Target: p.Images["worker"].Target, Metadata: map[string]any{},
	}
	saveQueryPlan(t, p)

	return p
}

func saveQueryPlan(t *testing.T, p release.Plan) {
	t.Helper()

	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}

	write(t, "plan.json", string(data))
}

func TestTargets(t *testing.T) {
	p := queryPlan(t)
	check := func(want string, flags ...string) {
		t.Helper()

		args := append([]string{"targets", "--plan", "plan.json"}, flags...)
		if got := call(t, true, args...); got != want {
			t.Errorf("%v: got %q, want %q", args, got, want)
		}
	}

	check("api\nreports\nworker\n")
	check("api\nreports\n", "--action", "build")
	check("worker\n", "--action", "reuse")
	check("[\n  \"api\",\n  \"reports\"\n]\n", "--format", "json", "--action", "build")

	for name, image := range p.Images {
		image.Action = "reuse"
		image.Digest = p.Images["worker"].Digest
		p.Images[name] = image
	}

	saveQueryPlan(t, p)
	check("", "--action", "build")
	check("[]\n", "--action", "build", "--format", "json")
	check("api\nreports\nworker\n", "--action", "reuse")
}

func TestImageFields(t *testing.T) {
	p := queryPlan(t)
	for _, tc := range []struct{ name, field, format, want string }{
		{"api", "target", "text", p.Images["api"].Target},
		{"worker", "digest", "text", p.Images["worker"].Digest},
		{"worker", "action", "text", "reuse"},
		{"api", "metadata.literal", "text", "$(exit 1); $HOME"},
		{"api", "metadata.assembly", "text", "Example.Api"},
		{"api", "metadata.assembly", "json", `"Example.Api"`},
		{"api", `metadata.config.a\.b`, "text", "true"},
		{"api", `metadata.config.a\.b`, "json", "true"},
		{"api", `metadata.config.a\\b`, "text", "1.25"},
		{"api", `metadata.config.a\\b`, "json", "1.25"},
		{"api", "metadata.optional", "json", "null"},
		{"api", "metadata.args", "json", "[\n  \"one\"\n]"},
		{"worker", "metadata", "json", "{}"},
	} {
		got := call(t, true, "image", tc.name, "--plan", "plan.json", "--field", tc.field, "--format", tc.format)
		if got != tc.want+"\n" {
			t.Errorf("%+v: got %q", tc, got)
		}
	}

	got := call(t, true, "image", "api", "--plan", "plan.json")

	want, err := json.MarshalIndent(p.Images["api"], "", "  ")
	if err != nil || got != string(want)+"\n" {
		t.Fatalf("full image: %s (%v)", got, err)
	}
}

func TestInvalidPlan(t *testing.T) {
	p := queryPlan(t)
	for _, change := range []func(*release.Plan){
		func(p *release.Plan) { p.Schema++ },
		func(p *release.Plan) { p.Commit = "HEAD" },
		func(p *release.Plan) { p.Platform = "other" },
		func(p *release.Plan) { p.Images = map[string]release.Target{} },
		func(p *release.Plan) { p.Registry = "invalid" },
		func(p *release.Plan) { p.Component = "INVALID" },
		func(p *release.Plan) { p.Version = "latest" },
	} {
		bad := p
		change(&bad)

		images := make(map[string]release.Target, len(bad.Images))
		for name, image := range bad.Images {
			image.Target = bad.Registry + "/" + bad.Component + "/" + name + ":" + bad.Version
			images[name] = image
		}

		bad.Images = images
		saveQueryPlan(t, bad)
		call(t, false, "targets", "--plan", "plan.json")
	}
}

func TestQueryErrors(t *testing.T) {
	p := queryPlan(t)

	call(t, false, "targets")
	call(t, false, "image", "api")

	for _, args := range [][]string{
		{"targets", "--action=push"}, {"targets", "--action="}, {"targets", "api"},
		{"targets", "--commit=HEAD"}, {"image"}, {"image", "unknown"}, {"image", "api", "worker"},
		{"image", "api", "--format=text"}, {"image", "api", "--format=yaml"},
	} {
		call(t, false, append(args, "--plan", "plan.json")...)
	}

	for _, field := range []string{"", "metadata", "metadata.optional", "metadata.args", "metadata.args.0",
		"metadata.", "metadata..key", `metadata.\q`, `metadata.key\`, "digest", "target.x"} {
		call(t, false, "image", "api", "--plan", "plan.json", "--field", field)
	}

	call(t, false, "image", "api", "--plan", "plan.json", "--field", "metadata.absent", "--format=json")

	// Even an unselected, filtered-out image must be checked before emitting anything.
	worker := p.Images["worker"]
	for _, change := range []func(*release.Target){
		func(i *release.Target) { i.Action = "build" },
		func(i *release.Target) { i.Action = "other" },
		func(i *release.Target) { i.Digest = "" },
		func(i *release.Target) { i.Digest = "sha256:bad" },
		func(i *release.Target) { i.Target = p.Images["api"].Target },
		func(i *release.Target) { i.Metadata = nil },
		func(i *release.Target) {
			i.Metadata = map[string]any{"pins": []any{map[string]any{"pin": json.Number("9007199254740993")}}}
		},
		func(i *release.Target) {
			i.Metadata = map[string]any{"pin": json.Number("0.10000000000000001")}
		},
	} {
		bad := worker
		change(&bad)
		p.Images["worker"] = bad
		saveQueryPlan(t, p)
		call(t, false, "targets", "--plan", "plan.json", "--action", "build")
		call(t, false, "image", "api", "--plan", "plan.json", "--field", "target")
	}
}
