#!/usr/bin/env bash
# Low-RAM snapshot of the anigraph catalog for the dashboards build.
#
# Runs ON THE CI RUNNER, not on the anigraph host.
# Server-side cost: psql streaming COPY + read-only file reads. No new
# processes left behind, no Python/duckdb on the server.
#
# Required env:
#   ANIGRAPH_HOST       e.g. anigraph.xyz or an internal IP
#   ANIGRAPH_SSH_USER   user with read access to the data dirs
#   PG_TUNNEL_PORT      local port forwarded to host's 5432 (default 55432)
#   SNAPSHOT_DIR        output dir (default ./data)
#
# TODO: configure the SSH key / known_hosts / PG password in repo secrets.

set -euo pipefail

: "${ANIGRAPH_HOST:?set ANIGRAPH_HOST}"
: "${ANIGRAPH_SSH_USER:?set ANIGRAPH_SSH_USER}"
PG_TUNNEL_PORT="${PG_TUNNEL_PORT:-55432}"
SNAPSHOT_DIR="${SNAPSHOT_DIR:-./data}"
PGPASSWORD="${PGPASSWORD:-anigraph}"

mkdir -p "$SNAPSHOT_DIR"/{pg,pipeline/recsys,pipeline/review_teacher,pipeline/interest_graph,sakugabooru,csvs,audit}

# Open an SSH tunnel to the host's postgres via a per-run ControlMaster socket
# so teardown is deterministic (no pgrep race) and concurrent snapshot runs
# don't collide.
SSH_CTRL="/tmp/ssh-anigraph-snapshot-$$.sock"
ssh -fN -M -S "$SSH_CTRL" \
    -o ExitOnForwardFailure=yes \
    -o ControlPersist=yes \
    -L "${PG_TUNNEL_PORT}:127.0.0.1:5432" \
    "${ANIGRAPH_SSH_USER}@${ANIGRAPH_HOST}"
trap 'ssh -S "$SSH_CTRL" -O exit "${ANIGRAPH_SSH_USER}@${ANIGRAPH_HOST}" 2>/dev/null || true; rm -f "$SSH_CTRL"' EXIT

PSQL=(psql -h 127.0.0.1 -p "${PG_TUNNEL_PORT}" -U anigraph -d anigraph -v ON_ERROR_STOP=1)

copy_csv() {
  # copy_csv <out_basename> <SELECT ...>
  local out="$1"; shift
  local query="$*"
  echo "[pg] $out"
  PGPASSWORD="$PGPASSWORD" "${PSQL[@]}" \
    -c "\\copy ($query) TO '$SNAPSHOT_DIR/pg/${out}.csv' WITH (FORMAT CSV, HEADER true)"
}

# --- Full small/medium dim & fact tables (streaming COPY, low RAM) ---
copy_csv anime "SELECT id, anilist_id, mal_id, title, title_english, title_romaji, title_native, title_ja, to_json(synonyms)::text AS synonyms, type, format, status, source, season, season_year, start_date, end_date, episodes, duration, average_score, mean_score, popularity, favourites, trending, country_of_origin, is_adult, cover_image, cover_image_extra_large, cover_image_large, cover_image_medium, cover_image_color, banner_image, keyframe_link, trailer_id, franchise_id, community_id, created_at, wikidata_qid, description IS NOT NULL AS has_description, wikipedia_en IS NOT NULL AS has_wikipedia_en, wikipedia_ja IS NOT NULL AS has_wikipedia_ja, livechart_id, notify_id, tvdb_id, tmdb_movie_id, tmdb_tv_id, tvmaze_id, mywaifulist_id, unconsenting_media_id, sakugabooru_tag, anidb_id, ann_id, animeplanet_slug, anisearch_id, annict_id, imdb_id, kaize_slug, kitsu_id, nautiljon_slug, otakotaku_id, shikimori_id, shoboi_id, silveryasha_id, simkl_id, trakt_id, trakt_type, sakugabooru_clip_count, op_count FROM anime"
copy_csv staff "SELECT id, staff_id, name_en, name_ja, language, to_json(primary_occupations)::text AS primary_occupations, gender, date_of_birth_year, date_of_death_year, home_town, sakugabooru_tag IS NOT NULL AS has_sakugabooru_tag, community_id, created_at FROM staff"
copy_csv studio "SELECT id, name, mal_id, image_url IS NOT NULL AS has_image, description IS NOT NULL AS has_description, wikidata_qid, wikipedia_en IS NOT NULL AS has_wikipedia_en, wikipedia_ja IS NOT NULL AS has_wikipedia_ja, website_url IS NOT NULL AS has_website, twitter_handle IS NOT NULL AS has_twitter, youtube_channel_id IS NOT NULL AS has_youtube, anime_count FROM studio"
copy_csv franchise "SELECT id, title, created_at FROM franchise"
copy_csv genre "SELECT id, name, anime_count FROM genre"
copy_csv tag "SELECT id, name, category, anime_count FROM tag"
copy_csv anime_genre "SELECT anime_id, genre_id FROM anime_genre"
copy_csv anime_studio "SELECT anime_id, studio_id, is_main FROM anime_studio"
copy_csv anime_tag "SELECT anime_id, tag_id, rank, score FROM anime_tag"
copy_csv anime_staff "SELECT anime_id, staff_id, to_json(role)::text AS role, weight FROM anime_staff"
copy_csv anime_relation "SELECT anime_id, related_anime_id, relation_type, relation_type_rank FROM anime_relation"
copy_csv anime_review "SELECT id, anime_id, source, source_review_id, score, review_date, length(coalesce(review_text,'')) AS review_text_len FROM anime_review"

# --- Coverage projections (PG-side aggregation; tiny output) ---
# anime_recommendation has 24M rows. Force a streaming Index-Only Scan +
# GroupAggregate (no hash, no sort, no parallel workers) so the server-side
# memory footprint is O(1) per group instead of ~work_mem for a HashAggregate.
echo "[pg] anime_recommendation_counts (streaming)"
PGOPTIONS='-c enable_hashagg=off -c max_parallel_workers_per_gather=0' \
PGPASSWORD="$PGPASSWORD" "${PSQL[@]}" \
  -c "\\copy (SELECT anime_id, count(*) AS n FROM anime_recommendation GROUP BY anime_id ORDER BY anime_id) TO '$SNAPSHOT_DIR/pg/anime_recommendation_counts.csv' WITH (FORMAT CSV, HEADER true)"
copy_csv anime_similar_op_ids "SELECT DISTINCT anime_id FROM anime_similar_op"
copy_csv anime_similar_description_ids "SELECT DISTINCT anime_id FROM anime_similar_description"
copy_csv anime_op_embedding "SELECT anime_id, op_number FROM anime_op_embedding"
copy_csv description_vector "SELECT anime_id, review_count, axis_vector IS NOT NULL AS has_axis_vector FROM description_vector"
copy_csv anime_tag_vector_ids "SELECT DISTINCT anime_id FROM anime_tag_vector"
copy_csv cf_item_embedding_ids "SELECT anime_id FROM cf_item_embedding"
copy_csv omega_item_embedding_ids "SELECT anime_id FROM omega_item_embedding"
copy_csv ultragcn_item_embedding_ids "SELECT anime_id FROM ultragcn_item_embedding"

# --- Sakugabooru ---
copy_csv sakugabooru_post "SELECT post_id, rating, source IS NOT NULL AS has_source, file_ext, fetched_at FROM sakugabooru_post"
copy_csv anime_sakugabooru_post "SELECT anime_id, post_id FROM anime_sakugabooru_post"
copy_csv staff_sakugabooru_post "SELECT staff_id, post_id FROM staff_sakugabooru_post"

# --- Descriptive axes ---
copy_csv descriptive_axis "SELECT id, name, positive_label, negative_label, source, bucket, confidence FROM descriptive_axis"
copy_csv descriptive_term "SELECT id, term, term_type, bucket, corpus_doc_pct, salience_score FROM descriptive_term"
copy_csv descriptive_axis_term "SELECT axis_id, term_id, pole FROM descriptive_axis_term"

# --- Cluster recommendation tables (replace the *_enriched.csv outputs
# from the recsys pipeline — same data, joined with anime metadata in
# the snapshot SELECT rather than emitted by a separate process). ---
copy_csv recsys_clusters_omega "SELECT c.cluster_id, c.anime_id, c.score, c.rank, c.is_bridge, a.title_romaji, a.title_english, a.format, a.season_year, a.average_score, a.popularity, a.episodes FROM omega_cluster_recommendation c JOIN anime a ON a.id = c.anime_id"
copy_csv recsys_cluster_recommendations "SELECT c.cluster_id, c.anime_id, c.score, c.rank, c.is_bridge, a.title_romaji, a.title_english, a.format, a.season_year, a.average_score, a.popularity, a.episodes FROM cf_cluster_recommendation c JOIN anime a ON a.id = c.anime_id"

# --- File artifacts (rsync) ---
# Path is RELATIVE to the SSH user's home so this works on whatever VPS
# user runs the CI (repo lives at ~/anigraph by convention).
# Trimmed to the few files that are genuinely file-only (small JSON
# metadata, pipeline.axes). Audit CSVs, sakugabooru match outputs, and
# cluster CSV outputs are all DROPPED — they're either now sourced
# from Postgres above or not worth the rsync round-trip.
RSYNC_OPTS=(-az --info=progress2 --ignore-missing-args)
RSYNC_REMOTE="${ANIGRAPH_SSH_USER}@${ANIGRAPH_HOST}:anigraph"

rsync_optional() {
  rsync "${RSYNC_OPTS[@]}" "$@" || echo "[rsync] optional copy missing/failed: $* (continuing)"
}

rsync_optional \
  "$RSYNC_REMOTE/pipeline/recsys/output/item_index.csv" \
  "$RSYNC_REMOTE/pipeline/recsys/output/model_meta.json" \
  "$SNAPSHOT_DIR/pipeline/recsys/"
rsync_optional \
  "$RSYNC_REMOTE/pipeline/review_teacher/artifacts/anime_embeddings_manifest.json" \
  "$RSYNC_REMOTE/pipeline/review_teacher/artifacts/train_meta.json" \
  "$SNAPSHOT_DIR/pipeline/review_teacher/"
rsync_optional \
  "$RSYNC_REMOTE/pipeline/axes.json" \
  "$SNAPSHOT_DIR/pipeline/"

# --- Convert PG CSVs to Parquet on the runner (DuckDB local; not on host) ---
# staff.primary_occupations and anime_staff.role are PG text[] arrays
# emitted as JSON strings (to_json(...)::text) in the CSV. We force
# those columns to read as VARCHAR (so DuckDB doesn't auto-detect them
# as lists), then from_json them into native VARCHAR[] in the parquet.
# Downstream sources/pages can then unnest() directly — no per-query
# JSON parsing, and no auto-detection flakiness.
SQL_FILE=$(mktemp)
{
  echo "SET memory_limit='2GB';"
  for f in "$SNAPSHOT_DIR"/pg/*.csv; do
    name=$(basename "$f" .csv)
    case "$name" in
      staff)
        echo "COPY (SELECT * REPLACE (from_json(primary_occupations, '[\"VARCHAR\"]') AS primary_occupations) FROM read_csv_auto('$f', SAMPLE_SIZE=-1, types={'primary_occupations': 'VARCHAR'})) TO '$SNAPSHOT_DIR/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
      anime_staff)
        echo "COPY (SELECT * REPLACE (from_json(role, '[\"VARCHAR\"]') AS role) FROM read_csv_auto('$f', SAMPLE_SIZE=-1, types={'role': 'VARCHAR'})) TO '$SNAPSHOT_DIR/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
      *)
        echo "COPY (SELECT * FROM read_csv_auto('$f', SAMPLE_SIZE=-1)) TO '$SNAPSHOT_DIR/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
    esac
  done
} > "$SQL_FILE"
duckdb < "$SQL_FILE"
rm -f "$SQL_FILE" "$SNAPSHOT_DIR"/pg/*.csv

echo "snapshot complete: $SNAPSHOT_DIR"
