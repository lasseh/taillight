# Production deploys release tags, cut on GitHub

ADR-0005 adopted `vX.Y.Z` tags but kept production on continuous deploy from `main`: "tags are for self-hosters and shipper-binary distribution, not a gate on deployment." No `v*` tag was ever cut, and the vegvesen Ansible role (`svv/netops-infra`, `roles/taillight`) still clones `main` and builds the images on the host, so production reports its version as `dev` and a deploy can't be named, compared or rolled back.

Maintainer decision (2026-12-23), answering the open release questions D1 to D3: production deploys a tag (D1: yes), the first release is `v0.2.0` (D2), and releases are cut on GitHub (D3). This replaces ADR-0005's last paragraph; the rest of ADR-0005 stands.

What changes:

- **Production runs a tag.** The role keeps building on the host from a checkout (option O1), so the step that copies the Juniper reference XLSX files into the api image keeps working and production needs no registry access. `taillight_branch` names a `vX.Y.Z` tag instead of `main`, and the build passes the tag as `TAILLIGHT_VERSION`. Pulling the GHCR images (option O2) was not chosen.
- **The tag is the version.** `git describe --tags --match 'v*'` stamps local builds; the release workflow stamps `taillight` and `taillight-shipper` with the tag. `frontend/package.json` and the OpenAPI `info.version` carry the same number, and `make release` refuses a tag they don't match. The `py-v*` (Python SDK) and `pkg/logshipper/v*` (Go module) tags are separate channels and never match `v*` stamping.
- **GitHub is the release source.** `release.yml` runs the full CI workflow on the tagged commit before it builds anything, and `make release` only tags a clean `main` that matches `origin/main` after `make test` and `make lint` pass. `.gitlab-ci.yml` stays a branch-pipeline mirror with no release job.
- **Rollback across a migration needs the newer binary.** The api container runs `migrate up` before `serve`. An older release started against a schema with migrations it doesn't have fails with `no migration found for version N` and never reaches `serve` (checked 2026-12-23 against a schema at 32 with migrations up to 31). To roll back, run `taillight migrate down --steps N` with the newer release first, N being the migrations added since the target release, then deploy the older tag. Release notes name the migrations each release adds.
