---
title: Cross-source linkage
---

```sql per_source
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')),
counts AS (
  SELECT 'mal' AS source, count(*) FILTER (WHERE mal_id IS NOT NULL) AS n, count(*) AS total FROM a UNION ALL
  SELECT 'anilist',          count(*) FILTER (WHERE anilist_id IS NOT NULL),       count(*) FROM a UNION ALL
  SELECT 'anidb',            count(*) FILTER (WHERE anidb_id IS NOT NULL),         count(*) FROM a UNION ALL
  SELECT 'ann',              count(*) FILTER (WHERE ann_id IS NOT NULL),           count(*) FROM a UNION ALL
  SELECT 'animeplanet',      count(*) FILTER (WHERE animeplanet_slug IS NOT NULL), count(*) FROM a UNION ALL
  SELECT 'anisearch',        count(*) FILTER (WHERE anisearch_id IS NOT NULL),     count(*) FROM a UNION ALL
  SELECT 'annict',           count(*) FILTER (WHERE annict_id IS NOT NULL),        count(*) FROM a UNION ALL
  SELECT 'imdb',             count(*) FILTER (WHERE imdb_id IS NOT NULL),          count(*) FROM a UNION ALL
  SELECT 'kaize',            count(*) FILTER (WHERE kaize_slug IS NOT NULL),       count(*) FROM a UNION ALL
  SELECT 'kitsu',            count(*) FILTER (WHERE kitsu_id IS NOT NULL),         count(*) FROM a UNION ALL
  SELECT 'livechart',        count(*) FILTER (WHERE livechart_id IS NOT NULL),     count(*) FROM a UNION ALL
  SELECT 'mywaifulist',      count(*) FILTER (WHERE mywaifulist_id IS NOT NULL),   count(*) FROM a UNION ALL
  SELECT 'nautiljon',        count(*) FILTER (WHERE nautiljon_slug IS NOT NULL),   count(*) FROM a UNION ALL
  SELECT 'notify',           count(*) FILTER (WHERE notify_id IS NOT NULL),        count(*) FROM a UNION ALL
  SELECT 'otakotaku',        count(*) FILTER (WHERE otakotaku_id IS NOT NULL),     count(*) FROM a UNION ALL
  SELECT 'shikimori',        count(*) FILTER (WHERE shikimori_id IS NOT NULL),     count(*) FROM a UNION ALL
  SELECT 'shoboi',           count(*) FILTER (WHERE shoboi_id IS NOT NULL),        count(*) FROM a UNION ALL
  SELECT 'silveryasha',      count(*) FILTER (WHERE silveryasha_id IS NOT NULL),   count(*) FROM a UNION ALL
  SELECT 'simkl',            count(*) FILTER (WHERE simkl_id IS NOT NULL),         count(*) FROM a UNION ALL
  SELECT 'trakt',            count(*) FILTER (WHERE trakt_id IS NOT NULL),         count(*) FROM a UNION ALL
  SELECT 'tvdb',             count(*) FILTER (WHERE tvdb_id IS NOT NULL),          count(*) FROM a UNION ALL
  SELECT 'tmdb_movie',       count(*) FILTER (WHERE tmdb_movie_id IS NOT NULL),    count(*) FROM a UNION ALL
  SELECT 'tmdb_tv',          count(*) FILTER (WHERE tmdb_tv_id IS NOT NULL),       count(*) FROM a UNION ALL
  SELECT 'tvmaze',           count(*) FILTER (WHERE tvmaze_id IS NOT NULL),        count(*) FROM a UNION ALL
  SELECT 'unconsenting',     count(*) FILTER (WHERE unconsenting_media_id IS NOT NULL), count(*) FROM a UNION ALL
  SELECT 'wikidata',         count(*) FILTER (WHERE wikidata_qid IS NOT NULL),     count(*) FROM a
)
SELECT source, n, total, 100.0 * n / total AS pct
FROM counts
ORDER BY pct DESC
```

```sql id_combo_counts
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  (mal_id IS NOT NULL) AS mal,
  (anilist_id IS NOT NULL) AS anilist,
  (anidb_id IS NOT NULL) AS anidb,
  (kitsu_id IS NOT NULL) AS kitsu,
  (imdb_id IS NOT NULL) AS imdb,
  count(*) AS n
FROM a
GROUP BY 1, 2, 3, 4, 5
ORDER BY n DESC
LIMIT 32
```

```sql orphans_per_source
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT 'has_anilist_only'   AS combo, count(*) FROM a WHERE anilist_id IS NOT NULL AND mal_id IS NULL AND anidb_id IS NULL UNION ALL
SELECT 'has_mal_only',                count(*) FROM a WHERE mal_id IS NOT NULL AND anilist_id IS NULL AND anidb_id IS NULL UNION ALL
SELECT 'has_anidb_only',              count(*) FROM a WHERE anidb_id IS NOT NULL AND mal_id IS NULL AND anilist_id IS NULL UNION ALL
SELECT 'has_none_of_three',           count(*) FROM a WHERE anilist_id IS NULL AND mal_id IS NULL AND anidb_id IS NULL
```

## % titles linked, by source

<BarChart data={per_source} x=source y=pct sort=false swapXY=true />

## ID combinations (MAL / AniList / AniDB / Kitsu / IMDb)

<DataTable data={id_combo_counts} />

## Orphans

<DataTable data={orphans_per_source} />
