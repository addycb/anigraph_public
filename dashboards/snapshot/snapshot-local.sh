#!/usr/bin/env bash
# Local snapshot for iterating on the dashboards docker build without
# pushing through CI. Uses `docker exec` for psql and a duckdb
# container for parquet conversion, so neither tool is needed on the
# host. Writes to ./dashboards/data so `docker build` finds it.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SNAPSHOT_DIR="${SNAPSHOT_DIR:-$REPO_ROOT/dashboards/data}"
PG_CONTAINER="${PG_CONTAINER:-anigraph-postgres}"

mkdir -p "$SNAPSHOT_DIR"/{pg,pipeline/recsys,pipeline/review_teacher,pipeline/interest_graph,sakugabooru,csvs,audit}

copy_csv() {
  local out="$1"; shift
  local query="$*"
  echo "[pg] $out"
  docker exec -i "$PG_CONTAINER" psql -U anigraph -d anigraph -v ON_ERROR_STOP=1 \
    -c "COPY ($query) TO STDOUT WITH (FORMAT CSV, HEADER true)" \
    > "$SNAPSHOT_DIR/pg/${out}.csv"
}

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

echo "[pg] anime_recommendation_counts (streaming)"
docker exec -i "$PG_CONTAINER" \
  env PGOPTIONS='-c enable_hashagg=off -c max_parallel_workers_per_gather=0' \
  psql -U anigraph -d anigraph -v ON_ERROR_STOP=1 \
  -c "COPY (SELECT anime_id, count(*) AS n FROM anime_recommendation GROUP BY anime_id ORDER BY anime_id) TO STDOUT WITH (FORMAT CSV, HEADER true)" \
  > "$SNAPSHOT_DIR/pg/anime_recommendation_counts.csv"

copy_csv anime_similar_op_ids "SELECT DISTINCT anime_id FROM anime_similar_op"
copy_csv anime_similar_description_ids "SELECT DISTINCT anime_id FROM anime_similar_description"
copy_csv anime_op_embedding "SELECT anime_id, op_number FROM anime_op_embedding"
copy_csv description_vector "SELECT anime_id, review_count, axis_vector IS NOT NULL AS has_axis_vector FROM description_vector"
copy_csv anime_tag_vector_ids "SELECT DISTINCT anime_id FROM anime_tag_vector"
copy_csv cf_item_embedding_ids "SELECT anime_id FROM cf_item_embedding"
copy_csv omega_item_embedding_ids "SELECT anime_id FROM omega_item_embedding"
copy_csv ultragcn_item_embedding_ids "SELECT anime_id FROM ultragcn_item_embedding"
copy_csv sakugabooru_post "SELECT post_id, rating, source IS NOT NULL AS has_source, file_ext, fetched_at FROM sakugabooru_post"
copy_csv anime_sakugabooru_post "SELECT anime_id, post_id FROM anime_sakugabooru_post"
copy_csv staff_sakugabooru_post "SELECT staff_id, post_id FROM staff_sakugabooru_post"
copy_csv descriptive_axis "SELECT id, name, positive_label, negative_label, source, bucket, confidence FROM descriptive_axis"
copy_csv descriptive_term "SELECT id, term, term_type, bucket, corpus_doc_pct, salience_score FROM descriptive_term"
copy_csv descriptive_axis_term "SELECT axis_id, term_id, pole FROM descriptive_axis_term"

# Cluster recommendation tables (replace recsys *_enriched.csv outputs).
copy_csv recsys_clusters_omega "SELECT c.cluster_id, c.anime_id, c.score, c.rank, c.is_bridge, a.title_romaji, a.title_english, a.format, a.season_year, a.average_score, a.popularity, a.episodes FROM omega_cluster_recommendation c JOIN anime a ON a.id = c.anime_id"
copy_csv recsys_cluster_recommendations "SELECT c.cluster_id, c.anime_id, c.score, c.rank, c.is_bridge, a.title_romaji, a.title_english, a.format, a.season_year, a.average_score, a.popularity, a.episodes FROM cf_cluster_recommendation c JOIN anime a ON a.id = c.anime_id"

# File copies from the local repo. Missing files are warned about but
# not fatal — dashboard pages with empty inputs render as "no data".
copy_if_exists() {
  local src="$1" dst="$2"
  if [ -e "$src" ]; then
    mkdir -p "$(dirname "$dst")"
    cp -r "$src" "$dst"
    echo "[file] $src -> $dst"
  else
    echo "[skip] missing: $src" >&2
  fi
}

copy_if_exists "$REPO_ROOT/pipeline/recsys/output/item_index.csv"   "$SNAPSHOT_DIR/pipeline/recsys/item_index.csv"
copy_if_exists "$REPO_ROOT/pipeline/recsys/output/model_meta.json"  "$SNAPSHOT_DIR/pipeline/recsys/model_meta.json"
copy_if_exists "$REPO_ROOT/pipeline/review_teacher/artifacts/anime_embeddings_manifest.json" "$SNAPSHOT_DIR/pipeline/review_teacher/anime_embeddings_manifest.json"
copy_if_exists "$REPO_ROOT/pipeline/review_teacher/artifacts/train_meta.json"               "$SNAPSHOT_DIR/pipeline/review_teacher/train_meta.json"
copy_if_exists "$REPO_ROOT/pipeline/axes.json"                       "$SNAPSHOT_DIR/pipeline/axes.json"

# Convert CSVs → Parquet using a one-shot debian container that
# downloads the duckdb CLI binary. Debian (glibc) because duckdb's
# linux-amd64 binary is glibc-compiled (alpine's musl rejects it).
echo "[duckdb] converting CSVs to parquet"
# staff.primary_occupations / anime_staff.role are PG text[] arrays
# emitted as JSON strings; force VARCHAR read then parse to native
# VARCHAR[] so downstream unnest() works without per-query parsing.
SQL=$(for f in "$SNAPSHOT_DIR"/pg/*.csv; do
  name=$(basename "$f" .csv)
  case "$name" in
    staff)
      echo "COPY (SELECT * REPLACE (from_json(primary_occupations, '[\"VARCHAR\"]') AS primary_occupations) FROM read_csv_auto('/data/pg/$name.csv', SAMPLE_SIZE=-1, types={'primary_occupations': 'VARCHAR'})) TO '/data/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
    anime_staff)
      echo "COPY (SELECT * REPLACE (from_json(role, '[\"VARCHAR\"]') AS role) FROM read_csv_auto('/data/pg/$name.csv', SAMPLE_SIZE=-1, types={'role': 'VARCHAR'})) TO '/data/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
    *)
      echo "COPY (SELECT * FROM read_csv_auto('/data/pg/$name.csv', SAMPLE_SIZE=-1)) TO '/data/pg/$name.parquet' (FORMAT PARQUET, COMPRESSION ZSTD);" ;;
  esac
done)
docker run --rm -v "$SNAPSHOT_DIR:/data" -e SQL="SET memory_limit='1GB'; $SQL" debian:bookworm-slim sh -c '
  set -e
  apt-get update -q > /dev/null && apt-get install -y --no-install-recommends curl unzip ca-certificates > /dev/null
  curl -fsSL https://github.com/duckdb/duckdb/releases/download/v1.1.3/duckdb_cli-linux-amd64.zip -o /tmp/duckdb.zip
  unzip -o /tmp/duckdb.zip -d /usr/local/bin/ > /dev/null
  echo "$SQL" | duckdb
' && rm -f "$SNAPSHOT_DIR"/pg/*.csv

echo
echo "snapshot complete: $SNAPSHOT_DIR"
echo
echo "next:"
echo "  docker build -f dashboards/Dockerfile . --target dist -t test-dashboards"
