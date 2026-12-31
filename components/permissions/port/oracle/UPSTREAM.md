Subset of https://github.com/gotgenes/pi-packages at commit a119b1472401b5b247de34d7421a8834f80a62d7, byte for byte: the root files
`package.json`, `pnpm-workspace.yaml`, `pnpm-lock.yaml`, `tsconfig.base.json`, `vitest.config.mjs`, and the directory
`packages/pi-permission-system` (`@gotgenes/pi-permission-system` 58.1.3, MIT; its LICENSE names MasuRii and Christopher D. Lasher).
The other packages of the repository are omitted. Added here, not part of the original: this file.
Install the dev dependencies (Pi 1.6.1 among them) with
`corepack pnpm install --frozen-lockfile --ignore-scripts --filter @gotgenes/pi-permission-system...` in this directory; the
original's own suite then runs with `pnpm test` in `packages/pi-permission-system`.
