package oci

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCacheMiss(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		miss   bool
	}{
		{404, `{"errors":[{"code":"NAME_UNKNOWN"}]}`, true},
		{404, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, true},
		{404, `{"errors":[{"code":"MANIFEST_UNKNOWN"},{"code":"DENIED"}]}`, false},
		{404, `{"errors":[{"code":"DENIED","Code":"MANIFEST_UNKNOWN"}]}`, false},
		{404, `{"errors":[{"code":"NAME_UNKNOWN"}],"Errors":[{"code":"NAME_UNKNOWN"}]}`, false},
		{404, "<html>not found</html>", false},
		{401, `{"errors":[{"code":"NAME_UNKNOWN"}]}`, false},
		{429, "retry", false},
		{500, "unavailable", false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprint(w, tc.body)
		}))
		repo := repository{s.URL, s.Client()}

		_, _, e := repo.get(t.Context(), "manifests", "v")
		if e == nil || IsMissing(e) != tc.miss {
			t.Errorf("%v: %v", tc, e)
		}

		_, _, e = repo.get(t.Context(), "blobs", "v")
		if e == nil || IsMissing(e) {
			t.Error("blob failure is not a cache miss")
		}

		s.Close()
	}
}

func TestRegistryContentEncoding(t *testing.T) {
	for _, tc := range []struct {
		encodings []string
		missing   bool
	}{
		{nil, true},
		{[]string{"Identity"}, true},
		{[]string{"gzip"}, false},
		{[]string{"identity", "gzip"}, false},
		{[]string{"identity, br"}, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Accept-Encoding") != "identity" {
				t.Error("expected identity encoding request")
			}

			for _, encoding := range tc.encodings {
				w.Header().Add("Content-Encoding", encoding)
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`)
		}))
		repo := repository{s.URL, s.Client()}
		_, _, err := repo.get(t.Context(), "manifests", "v")

		s.Close()

		if err == nil || IsMissing(err) != tc.missing {
			t.Errorf("Content-Encoding %q: %v", tc.encodings, err)
		}
	}
}

func TestRedirectedManifestResponse(t *testing.T) {
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifests/present" {
			w.Header().Set("Content-Type", ociManifest)
			_, _ = fmt.Fprint(w, `{}`)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"errors":[{"code":"NAME_UNKNOWN"}]}`)
	}))
	defer storage.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	client := storage.Client()
	client.CheckRedirect = checkRedirect
	repo := repository{origin.URL, client}

	if _, _, err := repo.get(t.Context(), "manifests", "absent"); err == nil || IsMissing(err) {
		t.Errorf("redirected 404 must not authorize a build: %v", err)
	}

	data, media, err := repo.get(t.Context(), "manifests", "present")
	if err != nil || media != ociManifest || string(data) != `{}` {
		t.Errorf("unexpected successful redirect result: %q, %q, %v", data, media, err)
	}
}

func TestAmbiguousCacheMiss(t *testing.T) {
	for _, headers := range [][]string{
		{"application/json; charset"},
		{"application/json", "text/html"},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for _, value := range headers {
				w.Header().Add("Content-Type", value)
			}

			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`)
		}))
		repo := repository{s.URL, s.Client()}
		_, _, err := repo.get(t.Context(), "manifests", "v")

		s.Close()

		if err == nil || IsMissing(err) {
			t.Errorf("accepted ambiguous Content-Type %q: %v", headers, err)
		}
	}
}

func TestIntegrity(t *testing.T) {
	h := Expected{"app", "v", strings.Repeat("a", 40)}
	config := []byte(
		fmt.Sprintf(
			`{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]},
			"config":{"Labels":{"org.opencontainers.image.version":"v","org.opencontainers.image.revision":%q}}}`,
			h.Commit,
		),
	)
	manifest := []byte(
		fmt.Sprintf(
			`{"schemaVersion":2,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
			ociConfig,
			digest(config),
			len(config),
		),
	)

	for _, fault := range []string{"", "config-as-manifest", "moved-tag", "tag-index", "header", "config", "index", "missing-config"} {
		t.Run(fault, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/blobs/") {
					if fault == "missing-config" {
						w.WriteHeader(404)
						return
					}

					if fault == "config" {
						_, _ = w.Write([]byte("broken"))
						return
					}

					_, _ = w.Write(config)

					return
				}

				w.Header().Set("Content-Type", ociManifest)

				switch fault {
				case "tag-index":
					if r.URL.Path == "/manifests/v" {
						w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
					}
				case "moved-tag":
					if r.URL.Path == "/manifests/v" {
						_, _ = w.Write([]byte("changed"))
						return
					}
				case "header":
					w.Header().Set("Docker-Content-Digest", digest(config))
				case "index":
					w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
				}

				_, _ = w.Write(manifest)
			}))
			defer s.Close()

			repo := repository{s.URL, s.Client()}

			ref := digest(manifest)
			if fault == "config-as-manifest" {
				ref = digest(config)
			}

			_, _, e := repo.Inspect(t.Context(), ref, h, "api", true)
			if (e == nil) != (fault == "") {
				t.Fatal(e)
			}
		})
	}
}

func TestRootFSMatchesManifest(t *testing.T) {
	h := Expected{"app", "v", strings.Repeat("a", 40)}
	id := digest([]byte("layer"))
	layer := fmt.Sprintf(
		`{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":5}`,
		id,
	)
	root := fmt.Sprintf(`{"type":"layers","diff_ids":[%q]}`, id)

	for _, tc := range []struct {
		name, root, layer string
		valid             bool
	}{
		{"valid", root, layer, true},
		{"compressed", strings.Replace(root, id, digest(nil), 1), strings.Replace(layer, ".tar", ".tar+gzip", 1), true},
		{"missing", `null`, layer, false},
		{"wrong-count", `{"type":"layers","diff_ids":[]}`, layer, false},
		{"wrong-type", strings.Replace(root, "layers", "unknown", 1), layer, false},
		{"invalid-digest", strings.Replace(root, id, "bad", 1), layer, false},
		{"wrong-uncompressed-digest", strings.Replace(root, id, digest(nil), 1), layer, false},
		{"invalid-layer-type", root, strings.Replace(layer, "layer.v1.tar", "index.v1+json", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := []byte(fmt.Sprintf(`{"os":"linux","architecture":"amd64","rootfs":%s,
				"config":{"Labels":{"org.opencontainers.image.version":"v","org.opencontainers.image.revision":%q}}}`, tc.root, h.Commit))
			manifest := []byte(
				fmt.Sprintf(
					`{"schemaVersion":2,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[%s]}`,
					ociConfig,
					digest(config),
					len(config),
					tc.layer,
				),
			)

			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/blobs/"+digest(config) {
					_, _ = w.Write(config)
					return
				}

				if r.URL.Path != "/manifests/v" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}

				w.Header().Set("Content-Type", ociManifest)
				_, _ = w.Write(manifest)
			}))
			defer s.Close()

			repo := repository{s.URL, s.Client()}

			_, _, err := repo.Inspect(t.Context(), "v", h, "api", false)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
		})
	}
}

func TestOptionalManifestFields(t *testing.T) {
	const format = `{"schemaVersion":2,%s"config":{"mediaType":%q,"digest":%q,"size":1},"layers":[]}`

	for _, tc := range []struct {
		field string
		valid bool
	}{
		{"", true},
		{`"mediaType":"` + ociManifest + `",`, true},
		{`"mediaType":null,`, false},
		{`"mediaType":"",`, false},
		{`"artifactType":null,`, false},
		{`"artifactType":"",`, false},
	} {
		manifest := fmt.Sprintf(format, tc.field, ociConfig, digest(nil))
		if _, err := parseManifest([]byte(manifest), ociManifest); (err == nil) != tc.valid {
			t.Errorf("field %q: expected valid=%t, got %v", tc.field, tc.valid, err)
		}
	}
}

func TestAMD64Variant(t *testing.T) {
	h := Expected{"app", "v", strings.Repeat("a", 40)}

	for _, tc := range []struct {
		field string
		valid bool
	}{
		{"", true},
		{`"variant":"v1",`, true},
		{`"variant":"v3",`, false},
		{`"variant":null,`, false},
		{`"variant":"v3","Variant":"v1",`, false},
	} {
		config := []byte(fmt.Sprintf(`{
			"os":"linux", "architecture":"amd64", %s
			"rootfs":{"type":"layers","diff_ids":[]},
			"config":{"Labels":{"org.opencontainers.image.version":"v","org.opencontainers.image.revision":%q}}
		}`, tc.field, h.Commit))

		_, err := h.checkConfig(config, int64(len(config)), nil, "api", false)
		if (err == nil) != tc.valid {
			t.Errorf("field %q: expected valid=%t, got %v", tc.field, tc.valid, err)
		}
	}
}

func TestConflictingFields(t *testing.T) {
	h := Expected{"app", "v", strings.Repeat("a", 40)}
	config := []byte(fmt.Sprintf(`{
		"os":"linux", "architecture":"arm64", "Architecture":"amd64", "rootfs":{"type":"layers","diff_ids":[]},
		"config":{"Labels":{"org.opencontainers.image.version":"v","org.opencontainers.image.revision":%q}}
	}`, h.Commit))

	if _, err := h.checkConfig(config, int64(len(config)), nil, "api", true); err == nil {
		t.Fatal("accepted conflicting architectures")
	}

	manifest := []byte(fmt.Sprintf(`{
		"schemaVersion":2, "layers":[],
		"config":{"mediaType":%q, "digest":"invalid", "Digest":%q, "size":1}
	}`, ociConfig, digest(config)))

	if _, err := parseManifest(manifest, ociManifest); err == nil {
		t.Fatal("accepted conflicting config digests")
	}
}

func TestAddress(t *testing.T) {
	for _, good := range []string{
		"registry.example.org/team",
		"registry-1.eu-west.example.org:5000/team",
		"localhost/team",
		"registry:5000/team",
		strings.Repeat("a", 63) + ".example.org/team",
	} {
		if err := Validate(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}

	for _, bad := range []string{
		"registry/team",
		"registry.-example.org/team",
		"registry-.example.org/team",
		"registry..example.org/team",
		strings.Repeat("a", 64) + ".example.org/team",
		strings.Repeat(strings.Repeat("a", 63)+".", 4) + "org/team",
		"https://host/x",
		"registry.example.org",
		"host/x:tag",
		"user:pass@host/team",
		"host/team@sha256:x",
		"host/../x",
		"host:99999/a",
	} {
		if Validate(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
