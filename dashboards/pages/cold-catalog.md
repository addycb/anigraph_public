---
title: Cold-catalog detector
---

> Proxy-based: production user-interaction tables are essentially empty, so this
> uses `popularity` + the absence of structural data (no staff / no studio / no
> genre / no cover / no description / no `anime_recommendation`).

```sql cold_candidates
WITH a AS (
  SELECT * FROM catalog.anime
  WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
),
staff_cnt  AS (SELECT anime_id, count(*) AS n FROM catalog.anime_staff  GROUP BY anime_id),
studio_cnt AS (SELECT anime_id, count(*) AS n FROM catalog.anime_studio GROUP BY anime_id),
genre_cnt  AS (SELECT anime_id, count(*) AS n FROM catalog.anime_genre  GROUP BY anime_id),
tag_cnt    AS (SELECT anime_id, count(*) AS n FROM catalog.anime_tag    GROUP BY anime_id),
pop_cutoff AS (SELECT quantile_cont(popularity, 0.05) AS p5 FROM a WHERE popularity IS NOT NULL),
joined AS (
  SELECT a.id, a.anilist_id, a.title, a.format, a.season_year,
         a.popularity, a.favourites,
         coalesce(sc.n, 0) AS staff_n,
         coalesce(dc.n, 0) AS studio_n,
         coalesce(gc.n, 0) AS genre_n,
         coalesce(tc.n, 0) AS tag_n,
         coalesce(rc.n, 0) AS rec_n,
         (a.cover_image_extra_large IS NULL) AS no_cover,
         (NOT a.has_description) AS no_description
  FROM a
  LEFT JOIN staff_cnt  sc ON sc.anime_id = a.id
  LEFT JOIN studio_cnt dc ON dc.anime_id = a.id
  LEFT JOIN genre_cnt  gc ON gc.anime_id = a.id
  LEFT JOIN tag_cnt    tc ON tc.anime_id = a.id
  LEFT JOIN catalog.anime_recommendation_counts rc ON rc.anime_id = a.id
)
SELECT *
FROM joined, pop_cutoff
WHERE staff_n = 0
  AND studio_n = 0
  AND genre_n = 0
  AND no_cover
  AND no_description
  AND rec_n = 0
  AND coalesce(popularity, 0) < coalesce(p5, 0)
ORDER BY coalesce(popularity, 0) ASC, season_year ASC
LIMIT 500
```

```sql cold_summary
WITH a AS (SELECT id FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')),
staff_cnt  AS (SELECT anime_id, count(*) AS n FROM catalog.anime_staff  GROUP BY anime_id),
studio_cnt AS (SELECT anime_id, count(*) AS n FROM catalog.anime_studio GROUP BY anime_id),
genre_cnt  AS (SELECT anime_id, count(*) AS n FROM catalog.anime_genre  GROUP BY anime_id),
joined AS (
  SELECT a.id,
         coalesce(sc.n, 0) AS staff_n,
         coalesce(dc.n, 0) AS studio_n,
         coalesce(gc.n, 0) AS genre_n,
         coalesce(rc.n, 0) AS rec_n
  FROM a
  LEFT JOIN staff_cnt  sc ON sc.anime_id = a.id
  LEFT JOIN studio_cnt dc ON dc.anime_id = a.id
  LEFT JOIN genre_cnt  gc ON gc.anime_id = a.id
  LEFT JOIN catalog.anime_recommendation_counts rc ON rc.anime_id = a.id
)
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE staff_n = 0) AS no_staff,
  count(*) FILTER (WHERE studio_n = 0) AS no_studio,
  count(*) FILTER (WHERE genre_n = 0) AS no_genre,
  count(*) FILTER (WHERE rec_n = 0) AS no_recs,
  count(*) FILTER (WHERE staff_n = 0 AND studio_n = 0 AND genre_n = 0 AND rec_n = 0) AS no_anything
FROM joined
```

## Summary

<DataTable data={cold_summary} />

## Top 500 review candidates

<DataTable data={cold_candidates} rowShading=true link=anilist_id linkLabel=title />
