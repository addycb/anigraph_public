# Dashboards image — a thin carrier for the Evidence.dev static dist.
#
# CI runs the snapshot (out-of-band, before this build) and writes the
# data into ./data/, then we build the Evidence site and copy ONLY the
# resulting static files into the final stage. The runtime image is
# just an empty alpine + the static files at /dist — no node, no
# build tooling.
#
# On the VPS, the deploy script extracts /dist out of the image into
# /var/www/dashboards/ and the existing nginx serves it. No second
# nginx container, no running service.

# ---------- Stage 1: build the Evidence static site ----------
FROM node:20-bookworm-slim AS builder

WORKDIR /app

# Install deps in a cached layer. --legacy-peer-deps is needed because
# Evidence pins svelte@4.2.19 but transitive deps (svelte-preprocess
# et al.) request svelte 5 — npm 10's strict resolver treats it as a
# hard conflict. overrides in package.json force the conflicting
# packages back to the versions Evidence expects, and we pull the
# peer deps Evidence templates need (autoprefixer, postcss,
# git-remote-origin-url) directly so they're guaranteed to install.
COPY dashboards/package.json dashboards/package-lock.json* ./
RUN npm install --no-audit --no-fund --legacy-peer-deps

# Bring in the project + the snapshot data CI already prepared.
COPY dashboards/ ./

# Run the Evidence build. `data/` must be present (a directory or a
# symlink). CI's snapshot step writes to ./data before this stage.
RUN test -e data || { echo "dashboards/data missing — snapshot step did not populate it"; exit 1; } \
 && npm run sources \
 && npm run build

# ---------- Stage 2: tiny static carrier ----------
FROM alpine:3.20 AS dist
COPY --from=builder /app/build /dist
CMD ["sh", "-c", "echo 'static dist at /dist'; sleep infinity"]
