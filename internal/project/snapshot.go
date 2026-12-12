package project

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const Platform = "linux/amd64"

var oid = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

type entry struct {
	file, mode, kind, id string
	size                 int
}

type Component struct {
	Definition
	Dir  string
	tree []byte
}

type Snapshot struct {
	Commit     string
	Components map[string]*Component
}

// Git reserves the all-zero ID for an absent object in both hash formats.
func ValidCommit(id string) bool {
	return oid.MatchString(id) && strings.TrimLeft(id, "0") != ""
}

// Local refs/replace must not change the contents identified by a Git ID.
func snapshotGit(args ...string) *exec.Cmd {
	return exec.Command("git", append([]string{"--no-replace-objects"}, args...)...)
}

func git(args ...string) ([]byte, error) {
	b, e := snapshotGit(args...).Output()
	if e != nil {
		return nil, fmt.Errorf("git %s failed", args[0])
	}

	return b, nil
}

func within(p, root string) bool {
	return root == "." || p == root || strings.HasPrefix(p, root+"/")
}

func Discover(ref string) (Snapshot, error) {
	s := Snapshot{Components: map[string]*Component{}}

	// Resolve the caller's expression first: in rev:path a suffix such as
	// ^{commit} would otherwise become part of the literal path.
	raw, err := git("rev-parse", "--verify", "--end-of-options", ref)
	if err != nil {
		return s, err
	}

	id := strings.TrimSpace(string(raw))
	if !oid.MatchString(id) {
		return s, fmt.Errorf("expected a single Git object")
	}

	b, e := git("rev-parse", "--verify", "--end-of-options", id+"^{commit}")
	if e != nil {
		return s, e
	}

	s.Commit = strings.TrimSpace(string(b))
	if !ValidCommit(s.Commit) {
		return s, fmt.Errorf("invalid commit")
	}

	files, err := listTree(s.Commit)
	if err != nil {
		return s, err
	}

	if err := s.loadDefinitions(files); err != nil {
		return s, err
	}

	small := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.Components)) {
		if err := s.Components[name].indexInputs(files, small); err != nil {
			return s, err
		}
	}

	return s, rejectLFS(small)
}

func listTree(commit string) ([]entry, error) {
	b, err := git("ls-tree", "--full-tree", "-rlz", commit)
	if err != nil {
		return nil, err
	}

	files := []entry{}

	for row := range strings.SplitSeq(string(b), "\x00") {
		if row == "" {
			continue
		}

		hdr, p, _ := strings.Cut(row, "\t")

		f := strings.Fields(hdr)
		if len(f) != 4 {
			return nil, fmt.Errorf("invalid git tree")
		}

		size, _ := strconv.Atoi(f[3])
		files = append(files, entry{p, f[0], f[1], f[2], size})
	}

	slices.SortFunc(files, func(a, b entry) int { return strings.Compare(a.file, b.file) })

	return files, nil
}

func (s Snapshot) loadDefinitions(files []entry) error {
	for _, f := range files {
		if path.Base(f.file) != "meister.yaml" {
			continue
		}

		if !strings.HasPrefix(f.mode, "100") || !utf8.ValidString(f.file) {
			return fmt.Errorf("%q: expected regular declaration", f.file)
		}

		b, e := git("cat-file", "blob", f.id)
		if e != nil {
			return e
		}

		dir := path.Dir(f.file)

		d, e := parseDefinition(b, dir, files)
		if e != nil {
			return fmt.Errorf("%s: %w", f.file, e)
		}

		if s.Components[d.Name] != nil {
			return fmt.Errorf("duplicate component %s", d.Name)
		}

		for _, other := range s.Components {
			if within(dir, other.Dir) || within(other.Dir, dir) {
				return fmt.Errorf("nested components %s and %s", other.Name, d.Name)
			}
		}

		s.Components[d.Name] = &Component{Definition: d, Dir: dir}
	}

	if len(s.Components) == 0 {
		return fmt.Errorf("no components found")
	}

	return nil
}

// Only a directory in the selected Git tree can be traversed, even when
// a later .. removes it from the normalized input. A final link is a blob.
func resolveInput(dir, raw string, files []entry) (string, error) {
	current := dir
	parts := strings.Split(raw, "/")

	for i, part := range parts {
		if part == ".." && current == "." {
			return "", fmt.Errorf("input %q escapes the repository", raw)
		}

		current = path.Join(current, part)
		if i == len(parts)-1 || current == "." || part == "." || part == ".." || part == "" {
			continue
		}

		prefix := current + "/"

		pos, _ := slices.BinarySearchFunc(files, prefix, func(f entry, key string) int {
			return strings.Compare(f.file, key)
		})
		if pos == len(files) || !strings.HasPrefix(files[pos].file, prefix) {
			return "", fmt.Errorf("input %q: %q is not a Git directory", raw, current)
		}
	}

	return current, nil
}

func (c *Component) indexInputs(files []entry, small map[string]string) error {
	declaration := path.Join(c.Dir, "meister.yaml")
	found := make([]bool, len(c.Version.Inputs))

	var tree bytes.Buffer

	for _, f := range files {
		include := within(f.file, c.Dir)
		for i, p := range c.Version.Inputs {
			if within(f.file, p) {
				include = true
				found[i] = true
			}
		}

		if !include || f.file == declaration {
			continue
		}

		if f.kind != "blob" {
			return fmt.Errorf("%s: unsupported submodule %s", c.Name, f.file)
		}

		if f.mode != "120000" && f.size <= 1024 {
			small[f.id] = f.file
		}

		fmt.Fprintf(&tree, "%s %s %s\t%s\x00", f.mode, f.kind, f.id, f.file)
	}

	for i, ok := range found {
		if !ok {
			return fmt.Errorf("%s: missing input %s", c.Name, c.Version.Inputs[i])
		}
	}

	c.tree = tree.Bytes()

	return nil
}

// Match a complete pointer, including historical URLs and extensions, rather
// than treating documentation mentioning the version URL as external input.
var lfsPointer = regexp.MustCompile(
	`^version (https://(git-lfs|hawser)\.github\.com/spec/v1|http://git-media\.io/v/2)\r?\n` +
		`(ext-[0-9]-[^ \r\n]+ sha256:[0-9a-f]{64}\r?\n)*` +
		`oid sha256:[0-9a-f]{64}\r?\nsize [+-]?[0-9]+$`,
)

func isLFSPointer(blob []byte) bool {
	pointer := bytes.TrimSpace(blob)
	if !lfsPointer.Match(pointer) {
		return false
	}

	// Git LFS indexes extensions by key before checking that distinct keys
	// have distinct single-digit priorities. Repeated identical keys are OK.
	var priorities [10][]byte

	for line := range bytes.SplitSeq(pointer, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("ext-")) {
			continue
		}

		key, _, _ := bytes.Cut(line, []byte(" "))

		priority := key[len("ext-")] - '0'
		if previous := priorities[priority]; previous != nil && !bytes.Equal(previous, key) {
			return false
		}

		priorities[priority] = key
	}

	// Git LFS parses the last field as a nonnegative signed 64-bit size.
	raw := pointer[bytes.LastIndexByte(pointer, ' ')+1:]
	size, err := strconv.ParseInt(string(raw), 10, 64)

	return err == nil && size >= 0
}

// Git LFS pointers fit in 1 KiB. Inspect only small input blobs in one process.
func rejectLFS(files map[string]string) error {
	if len(files) == 0 {
		return nil
	}

	ids := slices.Sorted(maps.Keys(files))
	cmd := snapshotGit("cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")

	out, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}

	if e = cmd.Start(); e != nil {
		return e
	}

	r := bufio.NewReader(out)

	var problem error

	for _, id := range ids {
		var (
			hash, kind string
			size       int
		)
		if _, e = fmt.Fscanln(
			r,
			&hash,
			&kind,
			&size,
		); e != nil || hash != id || kind != "blob" || size < 0 ||
			size > 1024 {
			problem = fmt.Errorf("invalid git blob")
			break
		}

		b := make([]byte, size+1)
		if _, e = io.ReadFull(r, b); e != nil {
			problem = e
			break
		}

		// The last byte is cat-file's separator, not part of the blob.
		if isLFSPointer(b[:size]) {
			problem = fmt.Errorf("unsupported Git LFS input %s", files[id])
			break
		}
	}

	_ = out.Close()

	e = cmd.Wait()

	if problem != nil {
		return problem
	}

	return e
}

func (c *Component) hashInput() ([]byte, error) {
	vars := map[string]string{}

	for _, k := range c.Version.Variables {
		v, ok := os.LookupEnv(k)
		if !ok || !utf8.ValidString(v) {
			return nil, fmt.Errorf("%s: missing or invalid variable %s", c.Name, k)
		}

		vars[k] = v
	}

	d, e := canonical(c.Definition)
	if e != nil {
		return nil, e
	}

	v, e := canonical(vars)
	if e != nil {
		return nil, e
	}

	var buf bytes.Buffer

	block := func(k string, b []byte) { fmt.Fprintf(&buf, "%s\x00%d\x00", k, len(b)); buf.Write(b) }
	block("recipe", []byte("component-v1"))
	block("platform", []byte(Platform))
	block("tree", c.tree)
	block("definition", d)
	block("variables", v)

	return buf.Bytes(), nil
}

func (c *Component) VersionHash() (string, error) {
	b, e := c.hashInput()
	if e != nil {
		return "", e
	}

	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
