# Contributing to Taillight

Thank you for your interest in contributing to Taillight! This guide will help you get started.

## Prerequisites

- Go 1.27+
- Node.js 20+
- Docker and Docker Compose
- PostgreSQL with TimescaleDB (or use Docker Compose)

## Development Setup

### Backend (API)

```sh
cd api
cp config.yml.example config.yml  # fill in database credentials
make build
make test
make lint
```

### Frontend

```sh
cd frontend
npm install
npm run dev           # start dev server
npm run build         # validate production build
make lint             # type-check
```

### Full Stack (Docker Compose)

```sh
docker compose up -d
```

## Making Changes

1. Fork the repository and create a feature branch
2. Make your changes
3. Run tests and linting before committing:
   ```sh
   cd api && make test && make lint
   cd frontend && npm run build
   ```
4. Commit with a descriptive message (see below)
5. Push your branch and open a pull request

## Commit Conventions

Use the format `type: description` (lowercase, imperative mood, no trailing period):

| Type | Purpose |
|------|---------|
| `feat` | New feature |
| `fix` | Bug fix |
| `refactor` | Code restructuring (no behavior change) |
| `test` | Adding or updating tests |
| `docs` | Documentation changes |
| `chore` | Maintenance tasks |
| `ci` | CI/CD changes |
| `build` | Build system changes |

Examples:
- `feat: add user lookup endpoint`
- `fix: handle nil pointer in session middleware`
- `test: add auth handler tests`
- `feat(auth): add token refresh`

## Branch Naming

Use the format `type/short-description`:
- `feat/user-lookup`
- `fix/nil-pointer-crash`
- `docs/api-reference`

## Pull Request Process

1. Ensure all tests pass and linting is clean
2. Update documentation if your change affects public APIs or configuration
3. Keep PRs focused — one logical change per PR
4. Fill out the PR template with a summary and test plan
5. A maintainer will review and merge your PR

## Cutting a Release (maintainers)

Releases are semver tags (`vX.Y.Z`) cut on GitHub; CI builds all artifacts on
tag push, and production deploys the tag (see `docs/adr/0007`).

1. On `main`, move the `[Unreleased]` entries in `CHANGELOG.md` under a new
   `## [vX.Y.Z] - YYYY-MM-DD` heading. Name any migrations the release adds,
   and anything people have to do, under `### Upgrading`, and update the links
   at the bottom of the file. Set `X.Y.Z` as the `version` in
   `frontend/package.json` and `info.version` in `api/docs/openapi.yml`.
   Commit and push.
2. Run `make release` from the repo root. It checks that you're on a clean
   `main` matching `origin/main`, the CHANGELOG section, and both version
   fields, runs `make test` and `make lint`, then tags `vX.Y.Z` and pushes
   the tag.
3. The tag triggers `.github/workflows/release.yml`. It runs the full CI on
   the tagged commit, then cross-builds the `taillight` and
   `taillight-shipper` binaries, creates the GitHub release with that
   version's CHANGELOG section as its text, and publishes the Docker image to
   `ghcr.io/lasseh/taillight`.

Rolling back across a migration: run `taillight migrate down --steps N`
with the newer release first, then deploy the older tag. An older release
refuses to start against migrations it doesn't have.

The `pkg/logshipper` Go module is tagged on its own as
`pkg/logshipper/vX.Y.Z`.

The Python SDK releases separately: bump the version in
`sdk/python/pyproject.toml`, then tag `py-vX.Y.Z` —
`.github/workflows/python-publish.yml` publishes it to PyPI.

## Code Style

### Go
- Follow standard Go conventions
- Use `fmt.Errorf("context: %w", err)` for error wrapping
- Write table-driven tests
- Use `log/slog` for structured logging

### Frontend
- TypeScript strict mode
- Vue 3 Composition API with `<script setup>`
- Tailwind CSS for styling

## Questions?

Open an issue if you have questions about contributing.
