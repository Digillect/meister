package project

import (
	"os"
	"strings"
	"testing"
)

const simpleDefinition = "schema: 1\nname: app\nimages: {api: {}}\n"

func TestSymlinksAreNeverFollowed(t *testing.T) {
	initGit(t)
	file(t, "app/meister.yaml", simpleDefinition)
	file(t, "outside", "old")

	if err := os.Symlink("../outside", "app/link"); err != nil {
		t.Fatal(err)
	}

	commit(t)
	before := hash(t, "app")

	file(t, "outside", "changed")
	commit(t)

	if hash(t, "app") != before {
		t.Fatal("followed a symlink to an undeclared input")
	}

	if err := os.Remove("app/meister.yaml"); err != nil {
		t.Fatal(err)
	}

	file(t, "outside", simpleDefinition)

	if err := os.Symlink("../outside", "app/meister.yaml"); err != nil {
		t.Fatal(err)
	}

	commit(t)

	if _, err := Discover("HEAD"); err == nil {
		t.Fatal("accepted a symlink instead of a declaration")
	}

	if _, err := Discover("HEAD~1"); err != nil {
		t.Fatalf("the selected commit should still be readable: %v", err)
	}
}

func TestLocalReplacementsDoNotChangeSnapshot(t *testing.T) {
	initGit(t)
	file(t, "meister.yaml", simpleDefinition)
	commit(t)
	original := current(t).Commit

	file(t, "meister.yaml", strings.Replace(simpleDefinition, "app", "other", 1))
	commit(t)
	command(t, "replace", original, "HEAD")

	s, err := Discover(original)
	if err != nil || s.Commit != original || s.Components["app"] == nil {
		t.Fatalf("local replacement affected snapshot: %+v, %v", s, err)
	}
}

func TestDiscoverRequiresCommit(t *testing.T) {
	initGit(t)
	file(t, "sub^{commit}/meister.yaml", simpleDefinition)
	file(t, "sub/file", "ordinary file")
	commit(t)

	for _, ref := range []string{"HEAD:sub", "HEAD:sub^{commit}", "HEAD^{tree}", "HEAD:sub/file"} {
		if _, err := Discover(ref); err == nil {
			t.Errorf("accepted non-commit %q", ref)
		}
	}

	command(t, "tag", "-a", "release", "-m", "annotated tag")
	want := current(t).Commit

	snapshot, err := Discover("release")
	if err != nil || snapshot.Commit != want {
		t.Fatalf("expected tagged commit %s, got %s: %v", want, snapshot.Commit, err)
	}
}

func TestInputCannotTraverseSymlink(t *testing.T) {
	initGit(t)
	file(t, "app/file", "local")
	file(t, "shared/file", "external")
	file(t, "shared/subdir/item", "item")
	file(t, "app/meister.yaml", simpleDefinition+"version: {inputs: [link/../file]}\n")

	if err := os.Symlink("../shared/subdir", "app/link"); err != nil {
		t.Fatal(err)
	}

	commit(t)

	if _, err := Discover("HEAD"); err == nil {
		t.Fatal("normalized away an intermediate symlink")
	}

	file(t, "app/meister.yaml", simpleDefinition+"version: {inputs: [../shared/subdir/../file]}\n")
	commit(t)

	if got := current(t).Components["app"].Version.Inputs[0]; got != "shared/file" {
		t.Fatalf("unexpected normalized input %q", got)
	}
}

func TestLFSLikeTextIsVersioned(t *testing.T) {
	initGit(t)
	file(t, "meister.yaml", simpleDefinition)
	commit(t)
	before := hash(t, "app")

	const version = "version https://git-lfs.github.com/spec/v1"
	file(t, "example", version+"-example\n")
	file(t, "notes", version+"\nnot a pointer\n")
	file(t, "incomplete", version+"\noid sha256:"+strings.Repeat("a", 64)+"\n")
	file(t, "overflow", version+"\noid sha256:"+strings.Repeat("a", 64)+"\nsize 9223372036854775808\n")
	commit(t)

	if hash(t, "app") == before {
		t.Fatal("ordinary files must contribute to the version")
	}
}

func TestLFSExtensionPriorities(t *testing.T) {
	for _, tc := range []struct {
		keys  string
		valid bool
	}{
		{"0-first 1-second", true},
		{"9-first 0-second", true},
		{"0-first 0-first", true},
		{"0-first 0-second", false},
		{"00-first", false},
		{"10-first", false},
		{"18446744073709551616-first", false},
	} {
		pointer := "version https://git-lfs.github.com/spec/v1\n"
		for _, key := range strings.Fields(tc.keys) {
			pointer += "ext-" + key + " sha256:" + strings.Repeat("a", 64) + "\n"
		}

		pointer += "oid sha256:" + strings.Repeat("b", 64) + "\nsize 123\n"
		if isLFSPointer([]byte(pointer)) != tc.valid {
			t.Errorf("extensions %q: expected valid=%t", tc.keys, tc.valid)
		}
	}
}

func TestPointerVersions(t *testing.T) {
	for _, version := range []string{
		"https://git-lfs.github.com/spec/v1",
		"https://hawser.github.com/spec/v1",
		"http://git-media.io/v/2",
	} {
		pointer := "version " + version + "\noid sha256:" + strings.Repeat("a", 64) + "\nsize 123\n"
		if !isLFSPointer([]byte(pointer)) {
			t.Errorf("unrecognized Git LFS pointer: %s", version)
		}
	}
}

func TestLFSPointerWithWhitespace(t *testing.T) {
	initGit(t)
	file(t, "meister.yaml", simpleDefinition)

	pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("a", 64) + "\nsize 123"
	for _, padded := range []string{
		pointer + "\n\n",
		" \t" + pointer + "\r\n \t",
		strings.TrimSuffix(pointer, "123") + "+123\n",
		strings.TrimSuffix(pointer, "123") + "9223372036854775807\n",
	} {
		file(t, "asset", padded)
		commit(t)

		if _, err := Discover("HEAD"); err == nil || !strings.Contains(err.Error(), "Git LFS") {
			t.Errorf("expected unsupported LFS input, got %v", err)
		}
	}
}

func TestExternalInputs(t *testing.T) {
	initGit(t)
	file(t, "meister.yaml", simpleDefinition)
	commit(t)

	base := current(t).Commit
	command(t, "update-index", "--add", "--cacheinfo", "160000,"+base+",vendor/lib")
	command(t, "commit", "-qm", "gitlink")

	if _, err := Discover("HEAD"); err == nil || !strings.Contains(err.Error(), "submodule") {
		t.Fatalf("expected unsupported submodule, got %v", err)
	}

	command(t, "update-index", "--force-remove", "vendor/lib")

	pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat(
		"a",
		64,
	) + "\nsize 1234\n"
	file(t, "asset", pointer)
	commit(t)

	if _, err := Discover("HEAD"); err == nil || !strings.Contains(err.Error(), "Git LFS") {
		t.Fatalf("expected unsupported LFS input, got %v", err)
	}
}
