---
name: tokenrouter-custom-upgrade
description: Safely sync a customized TokenFlux TokenRouter/Sub2API fork to a selected upstream release, preserve local behavior, validate migrations and tests, build an immutable custom Docker image, and optionally upgrade a production Compose deployment with verified backups and rollback points. Use for inspecting, updating, testing, or deploying this custom TokenRouter fork; do not use for routine account administration or an unmodified upstream installation.
---

# TokenRouter Custom Upgrade

Keep the custom fork reproducible while advancing it to an explicit upstream release. Treat source synchronization, image construction, and production deployment as separate authorization scopes.

## Start

1. Discover the repository root, deployment root, active branch, remotes, running image, and current application/database versions. Paths such as `/opt/sub2api` are hints from the current deployment, not universal assumptions.
2. Follow repository instructions before reading or changing business files. Load `project-doc` and read `docs/index.md`.
3. Determine the authorized mode from the user's request:
   - **Audit:** inspect differences and risk; do not modify source or production.
   - **Sync:** merge a selected upstream release and preserve custom source; do not deploy.
   - **Build:** sync if requested, run validation, and build a custom image; do not deploy.
   - **Deploy:** perform the full backup, cutover, migration, verification, and rollback-ready workflow. Production mutation requires an explicit upgrade/deploy request.
4. Use an exact upstream tag and an exact custom image tag. Never substitute `latest` for a requested release.

## Maintain the fork customization guide

Before every fork change or upstream merge, read `docs/fork_customizations.md` in the target checkout. Check the proposed changes against the affected entries.

- Add each new customization in the same change. Record the difference from upstream, the implementation entry point, and how to verify it.
- Update the existing entry in the same change when its behavior, implementation path, or regression coverage changes.
- When a customization is deleted, remove its entry and obsolete links in the same change. For a partial removal, document the behavior that still applies.

After a merge, check the affected entries against the merged code and tests. Investigate unexpected losses as regressions. Once upstream covers a customization in full, remove its entry if the fork has no remaining difference. [Guide maintenance rules](../../docs/fork_customizations.md#maintain_customizations)

## Route To Details

- For any source synchronization, read [references/repository-sync.md](references/repository-sync.md).
- Before accepting source or an image, read [references/validation.md](references/validation.md).
- Before touching production containers, data, `.env`, or Compose, read [references/deployment.md](references/deployment.md).
- After a merge, run `scripts/check_customizations.sh <repo-root>` to catch silent loss of the known custom behavior.

## Current Customization Contract

Preserve these behaviors unless the user explicitly changes them:

- EasyPay active order queries use `GET /api.php`; payment creation and refunds remain POST. New order IDs use the upstream `tr_` prefix and notifications use upstream field validation.
- EasyPay transport errors must not expose the query URL because it contains the merchant key.
- EasyPay provider and service-level draft tests assert GET query parameters and credential redaction.
- The frontend Docker build uses a 4096 MiB Node heap; this affects build time only, not runtime memory.
- `website-docs/` remains a separate versioned VitePress site and is excluded from the main Docker build context.
- TLS profiles store `signature_algorithms_cert` for ClientHello extension 50. Extension 13 uses `signature_algorithms`.
- Profile queries use migration 259's historical metadata to exclude unpublished captures from the template list and runtime cache.
- The already-applied `259_add_tls_fingerprint_profile_verification.sql` is immutable. For v0.1.277, upstream migrations 259–265 use fork IDs 260–266. For v0.2.10, upstream migrations 266–296 use fork IDs 267–297. Migration 273 archives existing group prices; migration 282 transfers group price cards and billing settings into separate pricing configurations. Custom migration 298 preserves independent image rates across ordinary requests, public quotes, creative tasks, and batch funding snapshots.
- Vite production builds avoid the duplicate checker process while retaining the preceding `vue-tsc` typecheck.
- The provider Fast pricing option covers API Key providers and explicit client requests. DeepSeek tool price updates must preserve free Fast settings and independent image rates. A group can also charge eligible Fast usage at Standard through its pricing configuration. The catalog rate takes precedence when it is available, and provider statistics retain the group price.
- Migration 337 preserves the Standard-priced Fast setting on existing pricing configurations. Migration 315 retains prior latency measurements in the original tables under `legacy_*` column names.
- Migration 278 uses PostgreSQL's constant default for OpenAI history, restores the future default to `unknown`, and updates differing platform values. Rehearsals include every historical table and compare all usage fields, platform totals, balances, prices, and TLS settings before production cutover.

Use Git history and the diff against the recorded upstream commit to check for changes outside these items. Update the checker and its expectations when a rule it checks changes.

## Non-Negotiable Invariants

- Do not use the in-app updater for this fork. It downloads the official binary and can overwrite custom code while leaving Compose pointed at an older custom image.
- Never push or print production `.env`, database dumps, Redis data, credentials, API keys, or account exports.
- Preserve a dirty worktree before merging. Create recoverable source artifacts and commit custom changes by purpose; do not discard or overwrite unknown changes.
- Review every upstream migration. Allocate migration IDs from the fork's actual maximum, update exact filename references, and never alter an already-applied migration.
- A binary/image rollback does not undo database migrations. Never delete `schema_migrations` rows as a rollback technique.
- Build with explicit `VERSION`, source commit, and build date. Verify the version from the finished image before production cutover.
- Keep the previous image and a validated final backup until post-deployment checks pass.
- Do not send a real payment, consume a user's API key, or call a paid upstream merely for smoke testing unless explicitly authorized.

## Completion

Report the upstream tag, custom source commit, image tag and ID, preserved customizations, tests run, backup location, applied migrations, health/log checks, data-count comparison, and any intentionally untested external workflow. Keep the worktree clean and identify anything not pushed to the user's GitHub repository.
