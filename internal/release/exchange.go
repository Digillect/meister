package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/Digillect/meister/internal/project"
	jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
	"golang.org/x/sys/unix"
)

type Header struct {
	Schema    int    `json:"schema"`
	Component string `json:"component"`
	Commit    string `json:"commit"`
	Version   string `json:"version"`
	Registry  string `json:"registry"`
	Platform  string `json:"platform"`
	RunID     string `json:"run_id,omitempty"`
}

type Target struct {
	Action   string         `json:"action"`
	Target   string         `json:"target"`
	Digest   string         `json:"digest,omitempty"`
	Metadata map[string]any `json:"metadata"`
}

type Plan struct {
	Header
	Images map[string]Target `json:"images"`
}

type Image struct {
	Digest       string `json:"digest"        yaml:"digest"`
	Origin       string `json:"origin"        yaml:"-"`
	OriginCommit string `json:"origin_commit" yaml:"origin_commit"`
}

type Result struct {
	Header
	Images map[string]Image `json:"images"`
}

type Run struct {
	Snapshot     project.Snapshot
	Registry, ID string
	Jobs         int
}

func (r Run) header(name string) (Header, error) {
	if !utf8.ValidString(r.ID) {
		return Header{}, errors.New("run ID must be valid UTF-8")
	}

	c := r.Snapshot.Components[name]
	if c == nil {
		return Header{}, fmt.Errorf("unknown component %q", name)
	}

	// Docker limits the path independently of the registry host and tag.
	_, namespace, _ := strings.Cut(r.Registry, "/")
	for image := range c.Images {
		if len(namespace)+len(name)+len(image)+2 > 255 {
			return Header{}, fmt.Errorf("%s/%s: repository path exceeds 255 bytes", name, image)
		}
	}

	version, e := c.VersionHash()
	if e != nil {
		return Header{}, e
	}

	return Header{1, name, r.Snapshot.Commit, version, r.Registry, project.Platform, r.ID}, nil
}

func (h Header) target(image string) string {
	return h.Registry + "/" + h.Component + "/" + image + ":" + h.Version
}

func read(path string, dst any) error {
	return readAt(unix.AT_FDCWD, path, dst)
}

func readAt(dir int, path string, dst any) error {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

	fd, err := unix.Openat(dir, path, flags, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}

	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()

	info, e := file.Stat()
	if e != nil {
		return e
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: expected regular file", path)
	}

	b, e := io.ReadAll(file)
	if e != nil {
		return e
	}

	return decodeArtifact(path, b, dst)
}

// A typed round trip also rejects case-insensitive field aliases, missing
// fields and explicit nulls masquerading as omitted optional values.
func decodeArtifact(path string, b []byte, dst any) error {
	bad := fmt.Errorf("%s: invalid or duplicate JSON fields", path)
	if !utf8.Valid(b) || !json.Valid(b) {
		return bad
	}

	input, e := jcs.Transform(b)
	if e != nil {
		return bad
	}

	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	dec.DisallowUnknownFields()

	if dec.Decode(dst) != nil {
		return bad
	}

	out, e := json.Marshal(dst)
	if e != nil {
		return bad
	}

	normalized, e := jcs.Transform(out)
	if e != nil || !bytes.Equal(input, normalized) {
		return bad
	}

	return nil
}

func loadPlan(path string) (Plan, error) {
	var p Plan
	if path == "" {
		return p, errors.New("--plan is required")
	}

	e := read(path, &p)

	return p, e
}
