# Security Policy

## Supported Versions

kubectl-status only supports the latest released version. Security fixes are
made against `master` and shipped in the next release; older versions are not
patched separately.

## Project Continuity

kubectl-status is maintained by a single person, with no formal succession
plan. If the project goes dormant, forking is the expected path for continued
maintenance.

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues,
discussions, or pull requests.**

Instead, report them privately by:

- Using GitHub's [private vulnerability reporting](https://github.com/bergerx/kubectl-status/security/advisories/new), or
- Emailing **bekirdo at gmail.com**

Please include as much of the following as you can:

- A description of the vulnerability and its potential impact.
- Steps to reproduce, including the command(s) run and, if applicable, a
  minimal (sanitized) Kubernetes manifest or `-o yaml` object that triggers
  the issue.
- The `kubectl status --version` and `kubectl version -o yaml` output.
- Any relevant logs (feel free to redact sensitive cluster data).

You should receive a response within a few days. If the issue is confirmed,
we will work on a fix and coordinate disclosure timing with you before any
public release notes or advisory are published.

## Scope

kubectl-status is a read-only `kubectl` plugin: it queries the Kubernetes API
and renders output locally, and does not itself expose network services. See
[ARCHITECTURE.md](ARCHITECTURE.md) for the actors and data flow behind this.
Of particular interest are issues such as:

- Template rendering bugs that could leak, mishandle, or execute untrusted
  data from cluster objects.
- Credential or secret exposure in rendered output or logs beyond what the
  user explicitly requested.
- Supply-chain issues in the build/release pipeline (e.g. `goreleaser`
  workflow, krew manifest).

## Secrets and Credentials Management Policy

This section documents how secrets and credentials used by the project are
stored, accessed, controlled, and rotated.

### Credentials Used by the Project

| Credential | Purpose | Storage / Access | Rotation |
|------------|---------|------------------|----------|
| **GitHub Actions `GITHUB_TOKEN`** | Authenticate CI workflows: GoReleaser creates the GitHub Release and uploads assets (`release.yml`), and the gitleaks action reads PR commits via the API (`security-checks.yml`) | Ephemeral, auto-provided by GitHub Actions per workflow run. Scoped via `permissions:` blocks in `.github/workflows/*.yml` — most workflows are `contents: read` only; `release.yml` alone grants `contents: write` (to publish the release) and `id-token: write` (for cosign OIDC, below). | Automatic — new token per workflow run. No long-lived token exists. |
| **cosign keyless OIDC signing** | Sign the release checksums file (`status_X.Y.Z_checksums.txt`) with `cosign sign-blob` (see `signs:` in `.goreleaser.yml`). Archives and their SBOMs (`<archive>.sbom.json`) are published unsigned; their integrity is covered indirectly via the signed checksums file. See [VERIFYING_RELEASES.md](VERIFYING_RELEASES.md). | No stored private key. Uses GitHub Actions' OIDC identity (`https://token.actions.githubusercontent.com`, via `id-token: write` in `release.yml`) to request a short-lived certificate from Fulcio at release time. The certificate binds to the workflow (`release.yml`) and the git tag ref (`refs/tags/vX.Y.Z`). | Automatic — new certificate per release. No long-lived signing key to rotate. |
| **`CODECOV_TOKEN`** (stored secret) | Upload coverage and test-result reports to Codecov from `ci-test.yml` | Stored as a GitHub Actions `secret` in this repo's settings; referenced only in `.github/workflows/ci-test.yml` (the unit/e2e/template coverage upload steps, all with `fail_ci_if_error: false`, so a missing or expired token degrades to no upload rather than failing CI). | Rotated by the maintainer in Codecov/repo settings if compromised or expired. Revoking it only disables coverage upload. |
| **krew-release-bot webhook** (external service, no local credential) | Trigger the krew-index manifest update PR after a release | The `krew-release-bot` step in `release.yml` sends release metadata to the bot operator's hosted webhook; no token input is configured and no credential for it is stored in this repo. The resulting PRs in `kubernetes-sigs/krew-index` are authored by the bot's own `krew-release-bot` GitHub account using a credential maintained server-side by the bot operator. | N/A — managed by the bot operator, outside this project's control. |

Other than the stored `CODECOV_TOKEN` above, no other credentials (API keys, cloud provider tokens, database passwords, etc.) are used, stored, or accessed by this project's CI/CD or release pipeline.

### Preventing Accidental Secret Leakage

- **gitleaks** runs at two layers:
  - Pre-push hook (installed via `.pre-commit-config.yaml` → `make-security-check` hook) — runs `make gitleaks`, which scans the full git history before the push leaves the workstation.
  - CI workflow (`.github/workflows/security-checks.yml`) — scans full history on every PR, push to `master`, and daily schedule.
- Synthetic test fixtures in `tests/artifacts/` and `tests/e2e-artifacts/` that trip gitleaks rules are allowlisted by *fingerprint only* in the committed `.gitleaksignore`. The fingerprint contains no secret material. Adding a new allowlist entry requires running `make gitleaks-allow` and reviewing the diff — this deliberate friction prevents reflexively silencing a real leak.

### Incident Response: Leaked Secret Discovered

If a contributor or maintainer discovers a committed secret (real, not a test fixture):

1. **Do not** push a commit that merely deletes the secret — it remains in git history.
2. **Immediately rotate** the compromised credential at its source (e.g., revoke and regenerate `CODECOV_TOKEN` in Codecov/repo settings). The ephemeral `GITHUB_TOKEN` expires at the end of its workflow run, so there is nothing to rotate for it.
3. **Report** the incident via the project's vulnerability reporting process (see [Reporting a Vulnerability](#reporting-a-vulnerability) above), even if the secret has been rotated — we track exposure for downstream impact assessment.
4. **History rewrite** (e.g., `git filter-repo` or BFG Repo-Cleaner) may be needed to purge the secret from git history. **Only maintainers can perform this** — force-push to `master` is not permitted by default and requires maintainer coordination.
5. After rotation and history cleanup, verify `make gitleaks` passes clean.
