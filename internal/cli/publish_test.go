package cli

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPublishPinsDirectory(t *testing.T) {
	t.Chdir(t.TempDir())

	fd, err := openDirectory("results/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()

	// Deterministically replace the path between lookup and publication.
	if err := os.Rename("results", "original"); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(".", "results"); err != nil {
		t.Fatal(err)
	}

	if err := publishAt(fd, "app.json", []byte("data")); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat("app.json"); !os.IsNotExist(err) {
		t.Fatal("publication followed the replacement link")
	}

	data, err := os.ReadFile("original/app.json")
	if err != nil || string(data) != "data" {
		t.Fatalf("expected result in original directory: %q, %v", data, err)
	}
}
