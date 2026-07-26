# Backrest Agent Guide

## Develop

- Use Nix/direnv when available; otherwise install Go, Node 20+, pnpm, and GoReleaser.
- Build the UI before Go: `pnpm --prefix webui run build`; it is embedded in the server binary.
- Validate with `go test ./...` and `pnpm --prefix webui run check`.
- After changing `.proto` files, run `cd proto && buf generate` with all configured protoc plugins installed.

## Deploy

Production runs from `/home/nick/backrest/docker-compose.yml` as the `backrest` container. Use
`/home/nick/backrest/deploy.sh` for all deploys — it builds a statically-linked binary (CGO must
be disabled; the base image is Alpine/musl, and a dynamically-linked binary fails to exec with a
misleading "no such file or directory"), smoke-tests the image in an isolated container before
touching production, confirms no Restic task is running, archives `config/` and `data/` while
stopped, recreates only `backrest`, and rolls back automatically if verification fails.

- **When a feature or fix is complete and verified, propose a deploy — do not run it yourself
  unless explicitly asked.** State the short kebab-case feature-slug you'd use (matching the
  branch/feature name, e.g. `throughput-scheduling`) and the exact command, then ask the user to
  run it or confirm you should:
  ```
  /home/nick/backrest/deploy.sh <feature-slug>
  ```
  Stopping and recreating the production container is a hard-to-reverse, shared-system action;
  it needs explicit sign-off every time, even if a prior deploy was approved.
- The script refuses to run against an uncommitted source tree — commit first.
- Build/tag an immutable local image per deploy; never replace `latest`.
- Roll back with `/home/nick/backrest/deploy.sh rollback [timestamp]` (defaults to the most recent
  backup under `/home/nick/backrest-rollout-backup/`).
- Never use `docker compose down -v`; never test against production repositories or source mounts.
