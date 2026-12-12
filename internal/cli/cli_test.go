package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Digillect/meister/internal/release"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"go.yaml.in/yaml/v3"
)

func write(t *testing.T, p, s string) {
	t.Helper()

	if e := os.WriteFile(p, []byte(s), 0o600); e != nil {
		t.Fatal(e)
	}
}

func call(t *testing.T, ok bool, args ...string) string {
	t.Helper()

	var out bytes.Buffer

	e := Run(t.Context(), args, &out)
	if ok != (e == nil) {
		t.Fatalf("%v: %v %s", args, e, out.String())
	}

	if !ok && out.Len() != 0 {
		t.Fatal("output on error")
	}

	return out.String()
}

func setup(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("MEISTER_RUN_ID", "r1")
	t.Setenv("MEISTER_APPLICATION", "example")

	if e := os.MkdirAll("deep/backend", 0o755); e != nil {
		t.Fatal(e)
	}

	write(
		t,
		"deep/backend/meister.yaml",
		"schema: 1\nname: backend\nimages: {api: {a: [1, true, null]}, worker: {}}\n",
	)

	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "test"},
	} {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("%s: %v", b, e)
		}
	}
	// The in-memory distribution handler omits the media type on JSON errors.
	handler := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("MEISTER_REGISTRY", strings.TrimPrefix(server.URL, "http://")+"/team")
}

func push(t *testing.T, p release.Plan, k, arch, version, rev string) string {
	t.Helper()

	tag, e := name.NewTag(p.Images[k].Target)
	if e != nil {
		t.Fatal(e)
	}

	cfg := &v1.ConfigFile{
		OS:           "linux",
		Architecture: arch,
		RootFS:       v1.RootFS{Type: "layers", DiffIDs: []v1.Hash{}},
		Config: v1.Config{
			Labels: map[string]string{
				"org.opencontainers.image.version":  version,
				"org.opencontainers.image.revision": rev,
				"io.digillect.meister.image":        k,
			},
		},
	}

	img, e := mutate.ConfigFile(empty.Image, cfg)
	if e != nil {
		t.Fatal(e)
	}

	if e = remote.Write(tag, img); e != nil {
		t.Fatal(e)
	}

	h, e := img.Digest()
	if e != nil {
		t.Fatal(e)
	}

	return h.String()
}

func plan(t *testing.T) release.Plan {
	t.Helper()
	b := call(t, true, "plan", "backend")
	write(t, "plan.json", b)

	var p release.Plan
	if e := json.Unmarshal([]byte(b), &p); e != nil {
		t.Fatal(e)
	}

	return p
}

func TestRelease(t *testing.T) {
	setup(t)

	if call(t, true, "components") != "backend\tdeep/backend\t2\n" {
		t.Fatal("inventory")
	}

	call(t, true, "describe", "backend", "--format", "json")

	p := plan(t)
	if strings.TrimSpace(call(t, true, "version", "backend")) != p.Version ||
		p.Images["api"].Action != "build" ||
		p.Images["worker"].Action != "build" {
		t.Fatal(p)
	}

	old := strings.Repeat("a", 40)
	api := push(t, p, "api", "amd64", p.Version, old)
	write(t, "built", `{"api":"`+api+`"}`)

	verify := []string{
		"verify",
		"--plan",
		"plan.json",
		"--built",
		"built",
		"--output",
		"results/backend.json",
	}
	call(t, false, verify...)
	call(t, false, "collect", "--results", "results")

	p = plan(t)
	if p.Images["api"].Digest != api || p.Images["api"].Action != "reuse" ||
		p.Images["worker"].Action != "build" {
		t.Fatal(p)
	}

	bad := push(t, p, "worker", "amd64", p.Version, old)
	write(t, "built", `{"worker":"`+bad+`"}`)
	call(t, false, verify...)
	worker := push(t, p, "worker", "amd64", p.Version, p.Commit)
	// A neutral packager returns the manifest digest directly.
	write(t, "built", `{"worker":"`+worker+`"}`)
	call(t, false, append(verify, "--run-id", "r2")...)
	call(t, true, verify...)
	call(t, false, verify...)

	collect := []string{"collect", "--results", "results"}
	first := call(t, true, collect...)

	// A project-side Bake adapter must ignore auxiliary keys and the config digest.
	bake := `{
		"worker":{"containerimage.digest":"` + worker + `","containerimage.config.digest":"` + api + `"},
		"buildx.build.warnings":[]
	}`

	var metadata struct {
		Worker struct {
			Digest string `json:"containerimage.digest"`
		} `json:"worker"`
	}
	if err := json.Unmarshal([]byte(bake), &metadata); err != nil {
		t.Fatal(err)
	}

	write(t, "bake-built", `{"worker":"`+metadata.Worker.Digest+`"}`)
	call(
		t,
		true,
		"verify",
		"--plan",
		"plan.json",
		"--built",
		"bake-built",
		"--output",
		"bake-results/backend.json",
	)

	if call(t, true, "collect", "--results", "bake-results") != first {
		t.Fatal("packager changed release")
	}

	var m release.Manifest
	if e := yaml.Unmarshal(
		[]byte(first),
		&m,
	); e != nil || m.Components["backend"].Images["api"].OriginCommit != old ||
		strings.Contains(first, "origin:") {
		t.Fatalf("%s %v", first, e)
	}

	call(t, false, append(collect, "--run-id", "r2")...)
	write(t, "results/extra.json", "{}")
	call(t, false, collect...)

	if e := os.Remove("results/extra.json"); e != nil {
		t.Fatal(e)
	}

	p = plan(t)
	if p.Images["worker"].Action != "reuse" {
		t.Fatal(p)
	}

	call(t, false, "verify", "--plan", "plan.json", "--built", "built")

	if e := os.Remove("results/backend.json"); e != nil {
		t.Fatal(e)
	}

	call(t, true, "verify", "--plan", "plan.json", "--output", "results/backend.json")

	if call(t, true, collect...) != first {
		t.Fatal("reuse changed release")
	}

	push(t, p, "worker", "arm64", p.Version, p.Commit)
	call(t, false, "plan", "backend")
	push(t, p, "worker", "amd64", "wrong", p.Commit)
	call(t, false, "plan", "backend")
}

func TestRunIDRequiresUTF8(t *testing.T) {
	setup(t)
	t.Setenv("MEISTER_RUN_ID", "job-\xff")

	call(t, false, "plan", "backend")
	call(t, true, "plan", "backend", "--run-id", "job-\uFFFD")
	call(t, false, "plan", "backend", "--run-id", "job-\xfe")
}

func TestPlanBinding(t *testing.T) {
	setup(t)
	p := plan(t)
	api := push(t, p, "api", "amd64", p.Version, p.Commit)
	worker := push(t, p, "worker", "amd64", p.Version, p.Commit)
	write(t, "built", `{"api":"`+api+`","worker":"`+worker+`"}`)

	args := []string{"verify", "--plan", "plan.json", "--built", "built"}
	call(t, true, args...)

	original := p.Images["api"]
	for _, change := range []func(*release.Target){
		func(t *release.Target) { t.Target = "other.example.org/team/backend/api:wrong" },
		func(t *release.Target) { t.Metadata = map[string]any{"a": false} },
		func(t *release.Target) { t.Digest = api },
		func(t *release.Target) { t.Action = "unknown" },
	} {
		modified := original
		change(&modified)
		p.Images["api"] = modified

		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}

		write(t, "plan.json", string(b))
		call(t, false, args...)
	}
}

func TestOutputRejectsSymlinkBeforeParent(t *testing.T) {
	t.Chdir(t.TempDir())

	if err := os.MkdirAll("other/subdir", 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("other/subdir", "link"); err != nil {
		t.Fatal(err)
	}

	if err := publish("link/../result.json", []byte("data")); err == nil {
		t.Fatal("accepted a parent traversal after a symlink")
	}

	if _, err := os.Lstat("other/result.json"); !os.IsNotExist(err) {
		t.Fatal("published in a different directory")
	}
}

func TestOutput(t *testing.T) {
	t.Chdir(t.TempDir())

	if e := os.Symlink("absent", "out"); e != nil {
		t.Fatal(e)
	}

	if publish("out", []byte("x")) == nil {
		t.Fatal("followed link")
	}

	if e := publish("dir/file", []byte("x")); e != nil {
		t.Fatal(e)
	}

	if publish("dir/file", []byte("y")) == nil {
		t.Fatal("overwrote result")
	}
}
