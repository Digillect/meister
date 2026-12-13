package release

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Digillect/meister/internal/project"
)

func TestStrictArtifacts(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, s := range []string{
		`{"images":{},"images":{}}`,
		`{"images":{},"im\u0061ges":{}}`,
		`{"Images":{}}`,
		`{"unknown":true}`,
		`{} {}`,
		`null`,
	} {
		if e := os.WriteFile("plan", []byte(s), 0o600); e != nil {
			t.Fatal(e)
		}

		if _, e := LoadPlan("plan"); e == nil {
			t.Errorf("accepted %s", s)
		}
	}

	if e := os.WriteFile("built", []byte(`{"api":"one","api":"two"}`), 0o600); e != nil {
		t.Fatal(e)
	}

	if read("built", &map[string]string{}) == nil {
		t.Fatal("duplicate digest")
	}
}

func TestRepositoryPathLength(t *testing.T) {
	const prefix = "team/sub/app/"

	for _, length := range []int{255, 256} {
		image := strings.Repeat("a", length-len(prefix))
		r := Run{Registry: "registry.example.org/team/sub"}
		r.Snapshot.Components = map[string]*project.Component{
			"app": {Definition: project.Definition{
				Schema: 1,
				Name:   "app",
				Images: map[string]map[string]any{image: {}},
			}},
		}

		_, err := r.header("app")
		if (err == nil) != (length == 255) {
			t.Errorf("repository length %d: %v", length, err)
		}
	}
}

func TestCollectUsesListedDirectory(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, dir := range []string{"other/subdir", "other/results", "results"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink("other/subdir", "link"); err != nil {
		t.Fatal(err)
	}

	r := Run{Registry: "registry.example.org/team"}
	r.Snapshot.Commit = strings.Repeat("a", 40)
	r.Snapshot.Components = map[string]*project.Component{
		"app": {Definition: project.Definition{Schema: 1, Name: "app", Images: map[string]map[string]any{"api": {}}}},
	}

	h, err := r.header("app")
	if err != nil {
		t.Fatal(err)
	}

	want := "sha256:" + strings.Repeat("b", 64)
	for dir, digest := range map[string]string{"other/results": want, "results": "sha256:" + strings.Repeat("c", 64)} {
		data, err := json.Marshal(Result{h, map[string]Image{"api": {digest, "build", h.Commit}}})
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(dir+"/app.json", data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	m, err := r.Collect("link/../results", "demo", "")
	if err != nil || m.Components["app"].Images["api"].Digest != want {
		t.Fatalf("expected result from other/results, got %+v: %v", m, err)
	}
}

func TestCollectRejectsMixedResults(t *testing.T) {
	t.Chdir(t.TempDir())

	r := Run{
		Snapshot: project.Snapshot{
			Commit:     strings.Repeat("a", 40),
			Components: map[string]*project.Component{},
		},
		Registry: "registry.example.org/team",
		ID:       "job",
	}
	for _, n := range []string{"backend", "frontend"} {
		r.Snapshot.Components[n] = &project.Component{
			Definition: project.Definition{
				Schema: 1,
				Name:   n,
				Images: map[string]map[string]any{"api": {}},
			},
		}
	}

	save := func(n string, x Result) {
		t.Helper()

		b, e := json.Marshal(x)
		if e != nil {
			t.Fatal(e)
		}

		if e = os.WriteFile(n+".json", b, 0o600); e != nil {
			t.Fatal(e)
		}
	}
	check := func(ok bool) {
		t.Helper()

		_, e := r.Collect(".", "demo", "")
		if ok != (e == nil) {
			t.Fatalf("want success %t: %v", ok, e)
		}
	}

	h, e := r.header("backend")
	if e != nil {
		t.Fatal(e)
	}

	x := Result{
		h,
		map[string]Image{"api": {"sha256:" + strings.Repeat("b", 64), "build", h.Commit}},
	}
	save("backend", x)
	check(false)
	save("frontend", x)
	check(false)

	x.Header, e = r.header("frontend")
	if e != nil {
		t.Fatal(e)
	}

	save("frontend", x)
	check(true)

	x.RunID = "other"
	save("frontend", x)
	check(false)

	x.RunID = r.ID
	x.Images["extra"] = x.Images["api"]
	save("frontend", x)
	check(false)
	delete(x.Images, "api")
	save("frontend", x)
	check(false)
}
