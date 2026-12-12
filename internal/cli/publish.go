package cli

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

func openChild(parent int, name string) (int, error) {
	fd, err := unix.Openat(parent, name, directoryFlags, 0)
	if err != unix.ENOENT || name == ".." {
		return fd, err
	}

	if err := unix.Mkdirat(parent, name, 0o755); err != nil && err != unix.EEXIST {
		return -1, err
	}

	return unix.Openat(parent, name, directoryFlags, 0)
}

// Resolve one component at a time, pinning the directory before descending.
// Never clean a path before checking it: that would hide links before '..'.
func openDirectory(dir string) (int, error) {
	start := "."
	if filepath.IsAbs(dir) {
		start = "/"
	}

	// Avoid following the system aliases /tmp and /var on macOS.
	if runtime.GOOS == "darwin" && (strings.HasPrefix(dir, "/tmp/") || strings.HasPrefix(dir, "/var/")) {
		dir = "/private" + dir
	}

	fd, err := unix.Open(start, directoryFlags, 0)
	if err != nil {
		return -1, err
	}

	for part := range strings.SplitSeq(dir, "/") {
		if part == "" || part == "." {
			continue
		}

		next, err := openChild(fd, part)
		_ = unix.Close(fd)

		if err != nil {
			return -1, err
		}

		fd = next
	}

	return fd, nil
}

func publish(path string, data []byte) error {
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid output path %q", path)
	}

	fd, err := openDirectory(dir)
	if err != nil {
		return fmt.Errorf("open output directory %q: %w", dir, err)
	}
	defer func() { _ = unix.Close(fd) }()

	if err := publishAt(fd, name, data); err != nil {
		return fmt.Errorf("publish %q: %w", path, err)
	}

	return nil
}

// Create, publish and remove the temporary file relative to the same directory
// descriptor. A concurrently replaced ancestor cannot redirect any of them.
func publishAt(dir int, name string, data []byte) error {
	temp := ".meister-" + rand.Text()
	flags := unix.O_CREAT | unix.O_EXCL | unix.O_WRONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW

	fd, err := unix.Openat(dir, temp, flags, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Unlinkat(dir, temp, 0) }()

	file := os.NewFile(uintptr(fd), temp)
	_, writeErr := file.Write(data)
	closeErr := file.Close()

	if writeErr != nil {
		return writeErr
	}

	if closeErr != nil {
		return closeErr
	}

	return unix.Linkat(dir, temp, dir, name, 0)
}
