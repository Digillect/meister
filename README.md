# Meister

**Component versioning and release management for containerized monorepos.**

Meister is a standalone command-line tool designed to help you plan builds, verify container images, and assemble releases from independently versioned components in a single Git repository.

> **Status:** Initial Go CLI, schema 1. The original Ruby implementation is preserved on the [meister-1.0](https://github.com/Digillect/meister/tree/meister-1.0) branch.

## Why Meister?

A Git commit captures the state of an entire monorepo. If you tag every image with the commit SHA, a change to the frontend gives the backend a new tag, too. You then have to rebuild or retag images whose inputs have not changed.

Meister calculates a version for each component from its build inputs. All images in the component share that version as their tag, but each image has its own digest. If only one image is missing from the registry, your build scripts can publish just that image.

## Key concepts

- **Application** — a collection of independently versioned components.
- **Component** — a directory with a `meister.yaml` file describing one or more container images.
- **Image** — an OCI image that can be built, verified, and reused independently.
- **Release** — a complete manifest of verified images pinned by digest for a specific Git commit.

## How it works

```mermaid
flowchart LR
    A[Discover components] --> B[Calculate versions]
    B --> C[Check registry]
    C -->|Missing images| D[Project builds and pushes images]
    C -->|Existing images| E[Verify by digest]
    D --> E
    E --> F[Assemble components.yaml]
```

Meister handles discovery, versioning, registry inspection, verification, and release assembly. Your project controls compilation, testing, packaging, and publishing. Your deployment tools decide how to run the verified images in each environment.

## Example

```text
my-application/
├── backend/
│   ├── meister.yaml
│   └── src/
├── frontend/
│   ├── meister.yaml
│   └── src/
└── deployment/
```

`backend/meister.yaml` describes three images:

```yaml
schema: 1
name: backend
images:
  api:
    assembly: Example.Api
  worker:
    assembly: Example.Worker
  reports:
    assembly: Example.Reports
    with_fonts: true
```

Your build scripts interpret `assembly` and `with_fonts`. Meister includes these values in the component version without needing to understand your programming language, framework, or build system.

## Build and run

Build with Go 1.26.7 or newer (`go build -o meister ./cmd/meister`). Put the binary on `PATH` and run it **in the application's Git checkout**. Meister reads the selected commit (`--commit`, default `HEAD`), not staged or uncommitted changes. Git must be installed. Docker Engine is not required.

```sh
meister components
meister describe backend --format json
meister version backend
```

These commands work offline. Omit the name to see all components. Use `--format json` for machine output. `version NAME` prints just the hash in text mode. `meister --version` reports the binary version instead.

### Container image

Stable releases provide `ghcr.io/digillect/meister` for Linux amd64 and arm64. The Alpine image includes Git and CA certificates. It has no `ENTRYPOINT`: the default command shows help, and a CI runner can start its own shell. For example, after `v2.0.0` is published:

```yaml
plan:
  image: ghcr.io/digillect/meister:2.0.0
  script:
    - meister plan backend --output plan.json
  artifacts:
    paths: [plan.json]
```

Set `MEISTER_REGISTRY` and provide read credentials for the application's registry as explained below. Pulling the public Meister image does not grant access to private application images. Pin the CLI image by exact version or digest in CI.

### CI exchange

Use fresh, private artifact directories per attempt. `--output` creates a new file and refuses to overwrite existing files. Otherwise the document goes to stdout; diagnostics go to stderr.

```sh
export MEISTER_APPLICATION=example
export MEISTER_REGISTRY=registry.example.org/team
export MEISTER_RUN_ID="$CI_PIPELINE_ID"  # optional, consistent across jobs

meister plan backend --output plans/backend.json
# Your packager pushes only the build targets and writes built/backend.json.
meister verify --plan plans/backend.json --built built/backend.json \
  --output results/backend.json

# Once every component has a result:
meister collect --results results --output components.yaml
```

- Flags `--application`, `--registry` and `--run-id` override the environment. `collect --ref` adds an informational Git ref. Use a registry host with a dot or an explicit port (or `localhost`) to avoid implicit Docker Hub references. Pass the same commit, registry, run ID and declared build variables throughout. Do not put credentials in these values.
- `plan` without a name returns a map for inspection. `verify` takes a **single** component plan. The packager returns a JSON object mapping each `build` image name to the full `sha256:…` manifest digest. For Buildx use `containerimage.digest`, not `containerimage.config.digest`. With no builds, pass `{}` or omit `--built`.
- `plan` and `verify` use Docker credentials and HTTPS (local loopback registries may use HTTP). `--jobs` controls concurrent image checks, default 4. Only a structured `MANIFEST_UNKNOWN` or `NAME_UNKNOWN` 404 permits a build. Use single `linux/amd64` OCI or Docker Schema 2 manifests (CPU variant omitted or `v1`) with `org.opencontainers.image.version` and `org.opencontainers.image.revision` labels. Optional `io.digillect.meister.component` and `io.digillect.meister.image` labels must match when present.
- `verify` checks pinned digests and also checks the advertised tag for new builds. It does not download layers. `collect` works offline and requires exactly one `<component>.json` per component. CI must protect artifact integrity and serialize publishing to the same repository and tag.

The result filename `<component>.json` and the repository path `<namespace>/<component>/<image>` must each fit in 255 bytes. The registry host and tag are not part of the path limit.

### Reading a saved plan without jq

`targets` and `image` validate one component plan without a checkout, Docker or Registry access. This checks internal consistency, not provenance or freshness; still run `verify` before collecting results.

```sh
meister targets --plan plan.json --action reuse --format json
meister image api --plan plan.json                     # whole record as JSON
meister image api --plan plan.json --field target
meister image api --plan plan.json --field metadata.packages --format json
meister image api --plan plan.json --field 'metadata.app\.name'
```

`targets` lists image **names** alphabetically, one per line. Omit `--action` for all images or select `build` or `reuse`. No matches is success with zero bytes of text or `[]` in JSON mode.

`image NAME --field PATH` prints strings without quotes, numbers and booleans as text, followed by a newline. Use `--format json` to preserve types, including `null`, arrays and objects (these three are errors in text mode). Without `--field` only JSON is supported. Paths traverse object keys, not array indices. Separate non-empty keys with dots; use `\.` for a literal dot and `\\` for a backslash. Missing fields (including `digest` on a build), unknown images and invalid plans fail in either format without partial output.

Example GitLab CI job using `plan.json` from a `plan` job. With `api` set to `build` and `worker` to `reuse`, only `api` reaches the project packager. With all images reused, the packager never runs. Treat values as data: quote arguments, never use `eval`, and validate project-specific inputs in the packager.

```yaml
package:
  needs: [plan]
  script:
    - |
      set -eu
      meister targets --plan plan.json --action build > build-names.txt
      if [ ! -s build-names.txt ]; then
        echo 'All images reused; skipping packaging'
      else
        while IFS= read -r name; do
          target=$(meister image "$name" --plan plan.json --field target)
          assembly=$(meister image "$name" --plan plan.json --field metadata.assembly)
          ./ci/package-image "$name" "$target" "$assembly" </dev/null
        done < build-names.txt
      fi
```

### Docker Buildx Bake

`meister bake generate` writes a Bake JSON file for the `build` images in a single component plan. `meister bake extract` converts a successful Bake run's metadata to the digest map consumed by `verify`. Both commands work without Git, Docker or registry access. They check consistency, not authenticity: use trusted plans, templates and build inputs. Only the project runs Docker and pushes images.

Example `template.json` (see also the [complete fixtures](internal/cli/testdata/bake)):

```json
{
  "defaults": {
    "context": "./publish/{{image}}",
    "dockerfile": "Dockerfile",
    "args": {"ASSEMBLY": "{{metadata.assembly}}"}
  },
  "images": {
    "reports": {"target": "runtime", "args": {"FONTS": "{{metadata.with_fonts}}"}}
  }
}
```

- `images` keys must belong to the plan. Per-image `context`, `dockerfile` and `target` (Dockerfile stage) replace defaults; string maps `args` and `labels` merge by key. Without overrides, Bake uses `.` and `Dockerfile`. Only these five options are accepted. The plan owns the target name, tag, platform and OCI version/revision labels. The two optional Meister identity labels are reserved too.
- Only effective string values of `build` targets are expanded. Use `{{image}}` or `{{metadata.path.to.key}}` for a string, number or boolean. Missing values, nulls, arrays and objects fail. No shell, environment lookup or recursive expansion; HCL template introducers are escaped for Bake.
- `--print-count` requires `--output` and prints the number of targets only after writing the file. Zero means **skip Bake**. `extract` then accepts no metadata and writes `{}`. Otherwise every build target needs a valid `containerimage.digest`; missing, duplicate or extra targets (including reused images) fail without partial output. Buildx's `buildx.build.*` fields are not targets.

GitLab CI example for a runner with Meister, Docker Buildx, registry credentials and prepared `publish/` directories. Use a fresh workspace. Never extract after a failed Bake run, even if it wrote metadata.

```yaml
package-backend:
  script:
    - |
      set -eu
      meister plan backend --output plan.json
      count=$(meister bake generate --plan plan.json --template template.json \
        --output bake.json --print-count)
      if [ "$count" -gt 0 ]; then
        docker buildx bake -f bake.json --push --provenance=false --sbom=false \
          --metadata-file bake-metadata.json
        meister bake extract --plan plan.json --metadata bake-metadata.json --output built.json
      else
        meister bake extract --plan plan.json --output built.json
      fi
      meister verify --plan plan.json --built built.json --output results/backend.json
  artifacts:
    paths: [results/backend.json]
```

### Version inputs

`version.inputs` adds Git paths relative to the declaration directory. `version.variables` names required, non-secret environment values. The `component-v1` recipe hashes sorted Git tree records, the normalized declaration and variable values (RFC 8785), and the fixed platform. Numeric metadata must preserve its decimal value through canonicalization; quote high-precision pins as strings. Normalized paths are relative to the Git root. A symlink contributes its own Git entry, never the target contents. Symlink declarations, LFS pointers and submodules in build inputs are rejected. See the [byte-level test vector](internal/project/snapshot_test.go).

### Development

```sh
go test -race ./...
go vet ./...
gofmt -l cmd internal
golangci-lint run --no-config --enable wsl_v5 ./...
goreleaser check
goreleaser release --snapshot --skip=publish,docker
```

Tests create temporary Git repositories and a local in-memory registry. The snapshot command above builds the archives without Docker or publishing. For local images use `goreleaser release --snapshot --skip=publish --clean` with Docker Buildx and support for both architectures. `--clean` replaces `dist/`. GoReleaser stages the binaries for `Dockerfile` and loads separate snapshot tags ending in `-amd64` and `-arm64` when a local Docker daemon is available. No stable tags are updated.

## Publishing releases

The [release workflow](.github/workflows/release.yml) runs on pushes of stable `vMAJOR.MINOR.PATCH` tags and release candidate tags such as `v2.0.0-rc-1`, not branch pushes. It runs `go vet` and race-enabled tests before publishing with the repository's `GITHUB_TOKEN`. Only the publish job requests `contents: write` and `packages: write`. Restrict creation of release tags to trusted maintainers.

- GitHub Releases receives Linux amd64/arm64 and macOS arm64 archives and `checksums.txt` (SHA-256).
- GHCR receives one multi-platform image. For example, `v2.0.0` publishes `ghcr.io/digillect/meister` with tags `2.0.0`, `2.0`, `2` and `latest`. Only stable releases update the moving aliases; publish stable versions in order. A release candidate such as `v2.0.0-rc-1` is marked as a GitHub prerelease and publishes only the `2.0.0-rc-1` image tag.

**First publication:** GitHub creates new container packages as private by default. An organization administrator or package admin must open [the Meister package](https://github.com/orgs/Digillect/packages/container/meister) → **Package settings** → **Change visibility** → **Public** and confirm, subject to organization policy. This is separate from repository visibility. If a package already exists, grant `Digillect/meister` write access under **Manage Actions access**. Verify anonymous pulls with a clean Docker configuration after changing visibility.

## Design principles

- **CI/CD agnostic.** Use your existing pipeline and registry.
- **Technology agnostic.** Bring your own build tools and packaging scripts.
- **Content-based versioning.** Reuse images when the component's build inputs have not changed.
- **Immutable releases.** Deploy verified images by digest, not mutable tags.
- **Build once, deploy everywhere.** Promote the same release across environments without rebuilding.
- **No Git mutations.** Pass the release manifest as an artifact without generated commits, automated pushes, or a separate deployment repository.

## Documentation

- [Initial architecture and design decisions](docs/20261212-initial.md) (in Russian)

## License

[MIT](LICENSE.txt)
