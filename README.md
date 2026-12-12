# Meister

**Component versioning and release management for containerized monorepos.**

Meister is a standalone command-line tool designed to help you plan builds, verify container images, and assemble releases from independently versioned components in a single Git repository.

> **Status:** The Go implementation is in the design stage. The original Ruby implementation is preserved on the [meister-1.0](https://github.com/Digillect/meister/tree/meister-1.0) branch.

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

In the proposed format, `backend/meister.yaml` describes three images:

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
