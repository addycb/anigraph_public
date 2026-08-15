# Anigraph catalog dashboards

Private, read-only Evidence.dev site reporting on the anime catalog (coverage,
quality, gaps, multilingual completeness, embedding/annotation rollout).

## Constraints (operational)

- **Zero runtime touch on the anigraph host.** No new processes, no daemons, no
  schema changes, no instrumentation. The host only ever serves streaming
  `pg_dump`/`COPY` responses to the snapshot job. See `snapshot/snapshot.sh`.
- **Low server RAM.** Snapshot uses `psql \copy` (streamed row-by-row, MB-scale
  memory) and `rsync` (file-level). Heavy tables (`anime_recommendation`, 24M
  rows) are *pre-aggregated server-side* to a per-anime count so only ~150k
  rows cross the wire. All Parquet conversion happens on the CI runner.
- **Admin-only web access.** The site is hosted on Cloudflare Pages behind
  Cloudflare Access (wired by you). The site itself has no auth and no
  fingerprinting; assume the entire surface is gated upstream. Do not expose
  the Pages preview URL publicly.

## Layout

```
dashboards/
├── sources/catalog/          # Evidence sources (DuckDB read_parquet/read_csv)
├── pages/                    # Dashboard markdown + SQL
├── snapshot/                 # Low-RAM extraction from the live host
└── data/                     # Symlink → snapshot mount (gitignored)
```

`data/` is a symlink. Point it at a fresh snapshot dir to build locally:

```
ln -s /path/to/snapshot dashboards/data
```

In CI, the workflow rsyncs the snapshot into `dashboards/data/`.

## Local dev

```
cd dashboards
npm install
npm run sources   # materialize sources into .evidence/template/static/data
npm run dev       # http://localhost:3000
```

## Build / deploy

GitHub Action at `.github/workflows/dashboards.yml`:

1. **Snapshot** — `snapshot/snapshot.sh` opens an SSH tunnel to the VPS and
   streams the catalog tables out via `psql \copy`, then converts CSV → Parquet
   on the runner.
2. **Build image** — `dashboards/Dockerfile` (multi-stage) runs `npm run sources
   && npm run build`, then copies the resulting static dist into a tiny
   `alpine:3.20` carrier image at `/dist`.
3. **Push** to `ghcr.io/addycb/anigraph-dashboards:{latest, <sha>}`.
4. **Deploy** — SSH to the VPS, `docker pull`, then atomically swap
   `/var/www/dashboards/` with the contents of the image's `/dist`. The
   existing nginx container has that path bind-mounted and serves it under
   `/dashboards/` behind HTTP Basic Auth.

### One-time VPS setup (per host)

```bash
# Both the htpasswd file and the dist dir live under the repo's data/
# directory because snap-installed Docker on the VPS can't access
# /var/www or /opt on the host (filesystem confinement). The repo path
# is already a docker-compose bind-mount source.
cd ~/anigraph

# 1. Create the htpasswd file (bcrypt). Pick any username; you'll be
#    prompted for the password. 644 because the nginx user inside the
#    container has a different UID than the host root; world-readable
#    is the simplest safe choice for a file that only contains a
#    bcrypted password hash.
mkdir -p data/dashboards-auth
htpasswd -B -c data/dashboards-auth/dashboards.htpasswd dashboards
chmod 644 data/dashboards-auth/dashboards.htpasswd

# 2. Create the dist dir (deploy job writes into it).
mkdir -p data/dashboards-dist
```

**Add more users later** with `htpasswd -B data/dashboards-auth/dashboards.htpasswd <newuser>` (no `-c` flag — that recreates the file).

If `htpasswd` isn't on the VPS, install it: `apt install apache2-utils` /
`dnf install httpd-tools`.

### Required GitHub secrets

The workflow reuses the same VPS SSH credentials the main CI deploy uses:

- `VPS_HOST` — hostname / IP
- `VPS_USER` — SSH user (typically the same as the docker-running user)
- `VPS_SSH_KEY` — private key (PEM)
- `ANIGRAPH_PG_PASSWORD` — Postgres password for the snapshot user (defaults
  to `anigraph` if unset, which works for the dev compose; set explicitly in
  prod)

No new secrets to add beyond what already exists for `ci.yml`, except
`ANIGRAPH_PG_PASSWORD` if your prod Postgres password differs from the
default.
