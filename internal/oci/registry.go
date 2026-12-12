package oci

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Digillect/meister/internal/project"
	jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const (
	ociManifest    = "application/vnd.oci.image.manifest.v1+json"
	dockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	ociConfig      = "application/vnd.oci.image.config.v1+json"
	dockerConfig   = "application/vnd.docker.container.image.v1+json"
)

var (
	digestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostLabel        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	portPattern      = regexp.MustCompile(`^[0-9]{1,5}$`)
	namespacePattern = regexp.MustCompile(`^(/[a-z0-9]+((\.|__?|-+)[a-z0-9]+)*)+$`)
	errMissing       = errors.New("manifest missing")
)

func ValidDigest(s string) bool { return digestPattern.MatchString(s) }

func IsMissing(e error) bool { return errors.Is(e, errMissing) }

func digest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func validJSON(b []byte) bool {
	if !utf8.Valid(b) || !json.Valid(b) {
		return false
	}

	_, e := jcs.Transform(b)

	return e == nil
}

type Registry struct {
	host      name.Registry
	namespace string
	auth      authn.Authenticator
	rt        http.RoundTripper
}

func Validate(address string) error {
	host, namespace, _ := strings.Cut(address, "/")

	reg, e := name.NewRegistry(host, name.StrictValidation)
	if e != nil || !namespacePattern.MatchString("/"+namespace) || reg.RegistryStr() != host {
		return errors.New("expected registry host/namespace")
	}

	hostname, port, hasPort := strings.Cut(host, ":")
	if len(hostname) > 253 {
		return errors.New("registry hostname exceeds 253 bytes")
	}

	for label := range strings.SplitSeq(hostname, ".") {
		if !hostLabel.MatchString(label) {
			return errors.New("invalid registry hostname label")
		}
	}

	if !hasPort && hostname != "localhost" && !strings.Contains(hostname, ".") {
		return errors.New(
			"use a fully qualified registry host or an explicit port to avoid Docker Hub fallback",
		)
	}

	if hasPort {
		n, _ := strconv.Atoi(port)
		if !portPattern.MatchString(port) || n < 1 || n > 65535 {
			return errors.New("invalid registry port")
		}
	}

	if reg.Scheme() != "https" && hostname != "localhost" && !net.ParseIP(hostname).IsLoopback() {
		return errors.New("use a TLS registry hostname outside loopback")
	}

	return nil
}

func Open(ctx context.Context, address string) (Registry, error) {
	if e := Validate(address); e != nil {
		return Registry{}, e
	}

	host, ns, _ := strings.Cut(address, "/")
	reg, _ := name.NewRegistry(host, name.StrictValidation)

	a, e := authn.Resolve(ctx, authn.DefaultKeychain, reg)
	if e != nil {
		return Registry{}, errors.New("cannot resolve Docker credentials")
	}

	return Registry{reg, ns, a, http.DefaultTransport}, nil
}

type repository struct {
	base   string
	client *http.Client
}

func (r Registry) Repo(ctx context.Context, component, image string) (repository, error) {
	path := r.namespace + "/" + component + "/" + image

	rt, e := transport.NewWithContext(
		ctx,
		r.host,
		r.auth,
		r.rt,
		[]string{"repository:" + path + ":pull"},
	)
	if e != nil {
		return repository{}, errors.New("registry authentication or connection failed")
	}

	client := &http.Client{
		Transport:     rt,
		Timeout:       30 * time.Second,
		CheckRedirect: checkRedirect,
	}

	base := r.host.Scheme() + "://" + r.host.RegistryStr() + "/v2/" + path

	return repository{base, client}, nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 || req.URL.Scheme != "https" {
		return errors.New("invalid redirect")
	}

	if req.URL.Host != via[0].URL.Host {
		req.Header.Del("Authorization")
	}

	return nil
}

// Only a structured distribution error on a manifest lookup can be a cache miss.
func (r repository) get(ctx context.Context, kind, ref string) ([]byte, string, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", r.base+"/"+kind+"/"+url.PathEscape(ref), nil)
	if e != nil {
		return nil, "", errors.New("invalid registry URL")
	}

	if kind == "manifests" {
		req.Header.Set("Accept", ociManifest+", "+dockerManifest)
	}

	req.Header.Set("Accept-Encoding", "identity")

	resp, e := r.client.Do(req)
	if e != nil {
		return nil, "", fmt.Errorf("%s request failed", kind)
	}
	defer func() { _ = resp.Body.Close() }()

	// Both digest checks and cache misses depend on the original response bytes.
	encodings := resp.Header.Values("Content-Encoding")
	if resp.Uncompressed || len(encodings) > 1 ||
		(len(encodings) == 1 && !strings.EqualFold(encodings[0], "identity")) {
		return nil, "", errors.New("unexpected registry Content-Encoding")
	}

	const limit = 8 << 20

	b, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil || len(b) > limit {
		return nil, "", errors.New("invalid registry response size")
	}

	var media string

	if kind == "manifests" &&
		(resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound) {
		types := resp.Header.Values("Content-Type")
		if len(types) != 1 {
			return nil, "", errors.New("missing or ambiguous manifest Content-Type")
		}

		media, _, e = mime.ParseMediaType(types[0])
		if e != nil {
			return nil, "", errors.New("invalid manifest Content-Type")
		}

		// A storage backend's 404 says nothing about the original tag. Go
		// records the preceding redirect in the final request's Response.
		direct := resp.Request != nil && resp.Request.Response == nil && resp.Request.URL.String() == req.URL.String()
		if direct && resp.StatusCode == http.StatusNotFound && media == "application/json" &&
			validJSON(b) && manifestMissing(b) {
			return nil, "", errMissing
		}
	}

	if resp.StatusCode != 200 {
		return nil, "", fmt.Errorf("registry %s HTTP %d", kind, resp.StatusCode)
	}

	h := digest(b)
	if strings.HasPrefix(ref, "sha256:") && h != ref {
		return nil, "", fmt.Errorf("%s digest mismatch", kind)
	}

	for _, header := range resp.Header.Values("Docker-Content-Digest") {
		if header != h {
			return nil, "", fmt.Errorf("%s digest header mismatch", kind)
		}
	}

	return b, media, nil
}

type descriptor struct {
	MediaType string
	Digest    string
	Size      *int64
}

func (d descriptor) valid() bool {
	return d.MediaType != "" && digestPattern.MatchString(d.Digest) && d.Size != nil && *d.Size >= 0
}

type Expected struct{ Component, Version, Commit string }

func (r repository) Inspect(
	ctx context.Context,
	ref string,
	h Expected,
	image string,
	built bool,
) (string, string, error) {
	b, media, e := r.get(ctx, "manifests", ref)
	if e != nil {
		return "", "", e
	}

	hash := digest(b)

	manifest, err := parseManifest(b, media)
	if err != nil {
		return "", "", err
	}

	b, _, err = r.get(ctx, "blobs", manifest.Config.Digest)
	if err != nil {
		return "", "", fmt.Errorf("config: %w", err)
	}

	rev, err := h.checkConfig(b, *manifest.Config.Size, manifest.Layers, image, built)
	if err != nil {
		return "", "", err
	}

	if built {
		tag, tagMedia, err := r.get(ctx, "manifests", h.Version)
		if err != nil {
			return "", "", fmt.Errorf("published tag: %w", err)
		}

		if tagMedia != media || digest(tag) != hash {
			return "", "", errors.New("published tag does not match manifest type or digest")
		}
	}

	return hash, rev, nil
}

type imageManifest struct {
	SchemaVersion int
	MediaType     json.RawMessage
	Config        descriptor
	Layers        []descriptor
	ArtifactType  json.RawMessage
}

func parseManifest(b []byte, media string) (*imageManifest, error) {
	if media != ociManifest && media != dockerManifest {
		return nil, errors.New("expected an OCI or Docker single-image manifest")
	}

	var m imageManifest

	fields := map[string]any{
		"schemaVersion": &m.SchemaVersion,
		"mediaType":     &m.MediaType,
		"config":        &m.Config,
		"layers":        &m.Layers,
		"artifactType":  &m.ArtifactType,
	}

	if !validJSON(b) || decodeFields(b, fields) != nil || m.SchemaVersion != 2 {
		return nil, errors.New("invalid manifest schema")
	}

	// Omission is allowed, but an explicit null or empty string is not.
	if m.MediaType != nil {
		var declared string
		if json.Unmarshal(m.MediaType, &declared) != nil || declared != media {
			return nil, errors.New("invalid manifest mediaType")
		}
	}

	if m.ArtifactType != nil || m.Layers == nil {
		return nil, errors.New("invalid image manifest")
	}

	if !m.Config.valid() ||
		(m.Config.MediaType != ociConfig && m.Config.MediaType != dockerConfig) {
		return nil, errors.New("invalid config descriptor")
	}

	for _, layer := range m.Layers {
		if !layer.valid() || !types.MediaType(layer.MediaType).IsLayer() {
			return nil, errors.New("invalid layer descriptor")
		}
	}

	return &m, nil
}

func checkRootFS(raw json.RawMessage, layers []descriptor) error {
	var (
		kind string
		ids  []string
	)

	fields := map[string]any{"type": &kind, "diff_ids": &ids}

	if decodeFields(raw, fields) != nil || kind != "layers" || ids == nil ||
		len(ids) != len(layers) {
		return errors.New("rootfs does not match manifest layers")
	}

	for i, id := range ids {
		if !ValidDigest(id) {
			return fmt.Errorf("invalid rootfs diff ID at layer %d", i)
		}

		// For compressed layers the uncompressed digest cannot be recomputed offline.
		switch types.MediaType(layers[i].MediaType) {
		case types.OCIUncompressedLayer,
			types.OCIUncompressedRestrictedLayer,
			types.DockerUncompressedLayer:
			if id != layers[i].Digest {
				return fmt.Errorf("rootfs digest mismatch at uncompressed layer %d", i)
			}
		}
	}

	return nil
}

func (h Expected) checkConfig(
	b []byte,
	size int64,
	layers []descriptor,
	image string,
	built bool,
) (string, error) {
	var (
		osName, architecture    string
		config, rootFS, variant json.RawMessage
	)

	fields := map[string]any{
		"os":           &osName,
		"architecture": &architecture,
		"variant":      &variant,
		"rootfs":       &rootFS,
		"config":       &config,
	}

	if int64(len(b)) != size || !validJSON(b) || decodeFields(b, fields) != nil {
		return "", errors.New("invalid image config")
	}

	if osName+"/"+architecture != project.Platform {
		return "", errors.New("unexpected image platform")
	}

	// The fixed linux/amd64 profile promises only the baseline CPU level.
	if variant != nil {
		var level string
		if json.Unmarshal(variant, &level) != nil || level != "v1" {
			return "", errors.New("unsupported amd64 variant")
		}
	}

	if err := checkRootFS(rootFS, layers); err != nil {
		return "", err
	}

	var labels map[string]string
	if err := decodeFields(config, map[string]any{"Labels": &labels}); err != nil {
		return "", errors.New("invalid image labels")
	}

	rev := labels["org.opencontainers.image.revision"]
	if labels["org.opencontainers.image.version"] != h.Version || !project.ValidCommit(rev) ||
		(built && rev != h.Commit) {
		return "", errors.New("invalid version or revision label")
	}

	for k, v := range map[string]string{"component": h.Component, "image": image} {
		if actual, ok := labels["io.digillect.meister."+k]; ok && actual != v {
			return "", fmt.Errorf("wrong %s label", k)
		}
	}

	return rev, nil
}
