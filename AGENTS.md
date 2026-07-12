# Backrest Agent Guide

## Develop

- Use Nix/direnv when available; otherwise install Go, Node 20+, pnpm, and GoReleaser.
- Build the UI before Go: `pnpm --prefix webui run build`; it is embedded in the server binary.
- Validate with `go test ./...` and `pnpm --prefix webui run check`.
- After changing `.proto` files, run `cd proto && buf generate` with all configured protoc plugins installed.

## Deploy

- Build/tag an immutable local image; do not replace `latest`.
- Before recreating Backrest, confirm no Restic task is running and archive `/config` and `/data` while the service is stopped.
- Preserve the previous image and Compose file. Recreate only Backrest: `docker compose up -d --no-deps --force-recreate backrest`.
- Verify image digest, restart count, UI response, and logs. Roll back immediately on startup or validation failure.
- Never use `docker compose down -v`; never test against production repositories or source mounts.
