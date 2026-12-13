package cli

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Digillect/meister/internal/release"
)

func bakeFile(t *testing.T, path string) string {
	t.Helper()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func bakeSetup(t *testing.T) {
	t.Helper()

	dir := t.TempDir()
	for _, file := range []string{"plan.json", "template.json", "metadata.json"} {
		write(t, dir+"/"+file, bakeFile(t, "testdata/bake/"+file))
	}

	t.Chdir(dir)
	t.Setenv("PATH", "")
}

func TestBake(t *testing.T) {
	bakeSetup(t)

	args := []string{"bake", "generate", "--plan", "plan.json", "--template", "template.json"}
	stdout := call(t, true, args...)
	call(t, false, append(args, "--print-count")...)

	args = append(args, "--output", "bake.json", "--print-count")
	if call(t, true, args...) != "2\n" || stdout != bakeFile(t, "bake.json") {
		t.Fatal("wrong count or inconsistent output")
	}

	call(t, false, args...) // No count when publication fails.

	var cfg release.BakeConfig
	if err := json.Unmarshal([]byte(stdout), &cfg); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(cfg.Group["default"].Targets, []string{"reports", "worker"}) || len(cfg.Target) != 2 {
		t.Fatal(stdout)
	}

	version := strings.Repeat("b", 64)

	for _, name := range []string{"reports", "worker"} {
		v := cfg.Target[name]
		if !slices.Equal(v.Tags, []string{"registry.example.invalid/team/backend/" + name + ":" + version}) ||
			!slices.Equal(v.Platforms, []string{"linux/amd64"}) || v.Context != "./publish/"+name ||
			v.Labels["org.opencontainers.image.version"] != version ||
			v.Labels["org.opencontainers.image.revision"] != strings.Repeat("a", 40) || v.Labels["example.name"] != name {
			t.Fatal(stdout)
		}
	}

	r, w := cfg.Target["reports"], cfg.Target["worker"]
	if r.Dockerfile != "Dockerfile.reports" || r.Target != "runtime" || r.Args["LEVEL"] != "2" ||
		r.Args["FONTS"] != "true" || r.Args["ASSEMBLY"] != "Example.Reports" || r.Labels["example.role"] != "reports" ||
		w.Dockerfile != "Dockerfile" || w.Args["FONTS"] != "false" || w.Labels["example.role"] != "service" {
		t.Fatal(stdout)
	}

	built := call(t, true, "bake", "extract", "--plan", "plan.json", "--metadata", "metadata.json")
	if built != "{\n  \"reports\": \"sha256:"+strings.Repeat("d", 64)+"\",\n  \"worker\": \"sha256:"+strings.Repeat("e", 64)+"\"\n}\n" {
		t.Fatal(built)
	}
}

func TestBakeComponentLength(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "tpl", `{}`)

	for _, size := range []int{250, 251} {
		component := strings.Repeat("c", size)
		version := strings.Repeat("b", 64)
		plan := release.Plan{
			Header: release.Header{
				Schema: 1, Component: component, Commit: strings.Repeat("a", 40),
				Version: version, Registry: "example.org/t", Platform: "linux/amd64",
			},
			Images: map[string]release.Target{"x": {
				Action: "reuse", Metadata: map[string]any{}, Digest: "sha256:" + version,
				Target: "example.org/t/" + component + "/x:" + version,
			}},
		}

		data, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}

		write(t, "plan", string(data))
		call(t, size == 250, "bake", "generate", "--plan", "plan", "--template", "tpl")
		call(t, size == 250, "bake", "extract", "--plan", "plan")
	}
}

func TestBakeReuse(t *testing.T) {
	bakeSetup(t)

	plan := strings.ReplaceAll(bakeFile(t, "plan.json"), `"build"`, `"reuse","digest":"sha256:`+strings.Repeat("a", 64)+`"`)
	write(t, "plan.json", plan)

	count := call(t, true, "bake", "generate", "--plan", "plan.json", "--template", "template.json", "--output", "empty", "--print-count")
	if count != "0\n" || !strings.Contains(bakeFile(t, "empty"), `"targets": []`) || !strings.Contains(bakeFile(t, "empty"), `"target": {}`) {
		t.Fatal("expected empty Bake group and targets")
	}

	if call(t, true, "bake", "extract", "--plan", "plan.json") != "{}\n" {
		t.Fatal("expected empty digest map")
	}

	call(t, false, "bake", "extract", "--plan", "plan.json", "--metadata", "metadata.json")
}

func TestBakeRejectsPartialOutput(t *testing.T) {
	bakeSetup(t)

	args := []string{"bake", "extract", "--plan", "plan.json", "--output", "built.json"}
	call(t, false, args...)

	good := bakeFile(t, "metadata.json")
	for _, bad := range []string{
		`{}`, `null`, `{"worker":{}}`,
		strings.Replace(good, `"worker"`, `"worker":{},"worker"`, 1),
		strings.Replace(good, `"containerimage.digest"`, `"containerimage.digest":"x","containerimage.digest"`, 1),
		strings.Replace(good, `"containerimage.digest"`, `"other"`, 1),
		strings.Replace(good, "sha256:eeee", "sha256:zzzz", 1),
		strings.Replace(good, `{`, `{"extra":{},`, 1),
		strings.Replace(good, `{`, `{"api":{},`, 1),
	} {
		write(t, "bad", bad)
		call(t, false, append(args, "--metadata", "bad")...)
	}

	if _, err := os.Stat("built.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published partial result")
	}
}

func TestBakeTemplate(t *testing.T) {
	bakeSetup(t)

	args := []string{"bake", "generate", "--plan", "plan.json", "--template", "tpl"}

	for _, bad := range []string{
		`{"defaults":{"tags":["wrong"]}}`, `{"defaults":{"platforms":[]}}`,
		`{"images":{"api":{"labels":{"org.opencontainers.image.version":"x"}}}}`,
		`{"defaults":{"labels":{"org.opencontainers.image.revision":"x"}}}`,
		`{"images":{"missing":{}}}`, `{"defaults":{"context":"{{metadata.missing}}"}}`,
		`{"defaults":{"context":"{{image"}}`, `{"defaults":{"context":"{{env.HOME}}"}}`,
		`{"images":{"reports":{"context":"{{metadata.options}}"}}}`,
	} {
		write(t, "tpl", bad)
		call(t, false, args...)
	}

	write(t, "tpl", `{"defaults":{"args":{"X":"{{metadata.assembly}}"}}}`)
	plan := strings.Replace(bakeFile(t, "plan.json"), "Example.Worker", "{{image}} ${HOME} %{if true} $(touch marker)", 1)
	write(t, "plan.json", plan)

	if !strings.Contains(call(t, true, args...), "{{image}} $${HOME} %%{if true} $(touch marker)") {
		t.Fatal("expected literal replacement")
	}

	for _, bad := range []string{
		strings.Replace(plan, "backend/worker:", "backend/other:", 1),
		strings.Replace(plan, "build", "skip", 1),
		strings.Replace(plan, "linux/amd64", "linux/arm64", 1),
		strings.Replace(plan, "sha256:", "bad:", 1),
	} {
		write(t, "plan.json", bad)
		call(t, false, args...)
	}
}
