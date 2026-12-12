package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func command(t *testing.T, args ...string) {
	t.Helper()

	if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
		t.Fatalf("%s: %v", b, e)
	}
}

func file(t *testing.T, p, s string) {
	t.Helper()

	if e := os.MkdirAll(filepath.Dir(p), 0o755); e != nil {
		t.Fatal(e)
	}

	if e := os.WriteFile(p, []byte(s), 0o644); e != nil {
		t.Fatal(e)
	}
}

func initGit(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	command(t, "init", "-q", "--object-format=sha1")
	command(t, "config", "user.name", "Test")
	command(t, "config", "user.email", "test@example.org")
}

func commit(t *testing.T) {
	t.Helper()

	command(t, "add", ".")
	command(t, "commit", "-qm", "test")
}

func current(t *testing.T) Snapshot {
	t.Helper()

	s, e := Discover("HEAD")
	if e != nil {
		t.Fatal(e)
	}

	return s
}

func hash(t *testing.T, name string) string {
	t.Helper()

	v, e := current(t).Components[name].VersionHash()
	if e != nil {
		t.Fatal(e)
	}

	return v
}

func TestValidCommitRejectsNullObjectID(t *testing.T) {
	for _, length := range []int{40, 64} {
		if ValidCommit(strings.Repeat("0", length)) {
			t.Errorf("accepted %d-digit null object ID", length)
		}

		if !ValidCommit(strings.Repeat("0", length-1) + "1") {
			t.Errorf("rejected nonzero %d-digit object ID with leading zeros", length)
		}
	}
}

func TestComponentV1(t *testing.T) {
	initGit(t)
	t.Setenv("SDK", "1.0")
	file(t, "app/file", "hello\n")
	file(
		t,
		"app/meister.yaml",
		"schema: 1\nname: app\nversion: {variables: [SDK]}\nimages: {api: {b: é, a: 1.0}}\n",
	)
	commit(t)

	const want = "recipe\x0012\x00component-v1" +
		"platform\x0011\x00linux/amd64" +
		"tree\x0062\x00100644 blob ce013625030ba8dba906f756967f9e9ca394464a\tapp/file\x00" +
		"definition\x00103\x00" + `{"images":{"api":{"a":1,"b":"é"}},"name":"app","schema":1,` +
		`"version":{"inputs":[],"variables":["SDK"]}}` +
		"variables\x0013\x00" + `{"SDK":"1.0"}`

	b, e := current(t).Components["app"].hashInput()
	if e != nil || string(b) != want {
		t.Fatalf("%q: %v", b, e)
	}

	v := hash(t, "app")
	if v != "d119be8e27895c096debe8a028a0d9da65cc3fd41163cab1c2bc5a7d0fd8a637" {
		t.Fatal(v)
	}

	file(
		t,
		"app/meister.yaml",
		"# reorder\nimages: {api: {a: 1, b: é}}\nversion: {variables: [SDK]}\nschema: 1\nname: app\n",
	)
	file(t, "deep/nested/ui/meister.yaml", "schema: 1\nname: ui\nimages: {web: {}}\n")
	commit(t)
	file(t, "app/file", "dirty")

	if hash(t, "app") != v {
		t.Fatal("unrelated change affected version")
	}

	ui := hash(t, "ui")
	t.Setenv("SDK", "2")

	if hash(t, "app") == v || hash(t, "ui") != ui {
		t.Fatal("pin")
	}

	t.Setenv("SDK", "1.0")
	file(t, "app/file", "hello\n")
	command(t, "update-index", "--chmod=+x", "app/file")
	command(t, "commit", "-qm", "mode")

	if hash(t, "app") == v {
		t.Fatal("mode")
	}
}

func TestInputs(t *testing.T) {
	initGit(t)

	const def = "schema: 1\nname: app\nversion: {inputs: [../common, ../common/x]}\nimages: {api: {}, worker: {pin: 1}}\n"
	file(t, "app/meister.yaml", def)
	file(t, "common/x", "x")
	commit(t)
	v := hash(t, "app")
	file(t, "common/x", "y")
	commit(t)

	v2 := hash(t, "app")
	if v == v2 {
		t.Fatal("common")
	}

	file(t, "app/meister.yaml", strings.Replace(def, "pin: 1", "pin: 2", 1))
	commit(t)

	if hash(t, "app") == v2 {
		t.Fatal("metadata")
	}

	file(t, "app/sub/meister.yaml", "schema: 1\nname: sub\nimages: {x: {}}\n")
	commit(t)

	if _, e := Discover("HEAD"); e == nil {
		t.Fatal("nested component")
	}
}

func TestOverflowRequiresQuotedString(t *testing.T) {
	const base = "schema: 1\nname: app\nimages: {api: {pin: %s}}\n"

	for _, pin := range []string{
		"1e400", "+1e400", ".5e500", "1.e400", "1_0e400",
		"0x10000000000000000", "-0X1_0000_0000_0000_0000",
		"0o" + strings.Repeat("7", 24),
		"+0b" + strings.Repeat("1", 65),
	} {
		raw := strings.Replace(base, "%s", pin, 1)
		if _, err := parseDefinition([]byte(raw), ".", nil); err == nil {
			t.Errorf("accepted overflowing numeric metadata %q", pin)
		}

		quoted := strings.Replace(base, "%s", `"`+pin+`"`, 1)

		d, err := parseDefinition([]byte(quoted), ".", nil)
		if err != nil || d.Images["api"]["pin"] != pin {
			t.Errorf("quoted string %q not preserved: %+v, %v", pin, d, err)
		}
	}
}

func TestComponentResultFilenameLength(t *testing.T) {
	for _, length := range []int{250, 251} {
		raw := strings.Replace(simpleDefinition, "name: app", "name: "+strings.Repeat("a", length), 1)

		_, err := parseDefinition([]byte(raw), ".", nil)
		if (err == nil) != (length == 250) {
			t.Errorf("component length %d: %v", length, err)
		}
	}
}

func TestSchemaRequiresInteger(t *testing.T) {
	for _, schema := range []string{"1.0", "1e0", `"1"`} {
		raw := strings.Replace(simpleDefinition, "schema: 1", "schema: "+schema, 1)
		if _, err := parseDefinition([]byte(raw), ".", nil); err == nil {
			t.Errorf("accepted schema: %s", schema)
		}
	}
}

func TestInvalid(t *testing.T) {
	for _, s := range []string{
		"images: {}",
		"images: {x: null}",
		"images: {x: {k: 1, k: 2}}",
		"images: {x: {k: !!str 1}}",
		"images: {x: {k: .inf}}",
		"images: {x: {k: 1.0000000000000001}}",
		"images: {x: {k: 1e-400}}",
		"images: {x: {}}\n---\n{}",
		"images: {x: {}}\nversion: {inputs: [../../x]}",
		"images: {x: {}}\nversion: {variables: [X, X]}",
		"images: {x: {}}\nversion: {inputs: [a, ./a]}",
		"images: {x: {}}\nunknown: 1",
		"images: {x: {}}\nname: dupe",
	} {
		if _, e := parseDefinition([]byte("schema: 1\nname: app\n"+s), "app", nil); e == nil {
			t.Errorf("accepted %s", s)
		}
	}

	if _, e := parseDefinition([]byte("schema: 2\nname: app\nimages: {x: {}}"), ".", nil); e == nil {
		t.Fatal("unknown schema")
	}
}
