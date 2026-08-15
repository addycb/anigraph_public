---
title: Data quality
---

```sql qual_overall
WITH a AS (
  SELECT * FROM catalog.anime
  WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
),
joins AS (
  SELECT a.id,
         (SELECT count(*) FROM catalog.anime_staff s WHERE s.anime_id = a.id) AS staff_n,
         (SELECT count(*) FROM catalog.anime_studio s WHERE s.anime_id = a.id) AS studio_n,
         (SELECT count(*) FROM catalog.anime_genre g WHERE g.anime_id = a.id) AS genre_n,
         (SELECT count(*) FROM catalog.anime_tag t WHERE t.anime_id = a.id) AS tag_n
  FROM a
)
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE title_english IS NULL) AS miss_title_en,
  count(*) FILTER (WHERE title_native IS NULL) AS miss_title_native,
  count(*) FILTER (WHERE title_romaji IS NULL) AS miss_title_romaji,
  count(*) FILTER (WHERE title_ja IS NULL) AS miss_title_ja,
  count(*) FILTER (WHERE NOT has_description) AS miss_description,
  count(*) FILTER (WHERE cover_image_extra_large IS NULL) AS miss_cover,
  count(*) FILTER (WHERE banner_image IS NULL) AS miss_banner,
  count(*) FILTER (WHERE episodes IS NULL) AS miss_episodes,
  count(*) FILTER (WHERE start_date IS NULL) AS miss_start_date,
  count(*) FILTER (WHERE mean_score IS NULL) AS miss_mean_score,
  count(*) FILTER (WHERE mal_id IS NULL) AS miss_mal_id
FROM a
```

```sql qual_relational
WITH a AS (
  SELECT id FROM catalog.anime
  WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
),
totals AS (SELECT count(*) AS n FROM a),
ws AS (SELECT count(DISTINCT s.anime_id)  AS n FROM catalog.anime_staff  s JOIN a ON a.id = s.anime_id),
wd AS (SELECT count(DISTINCT s.anime_id)  AS n FROM catalog.anime_studio s JOIN a ON a.id = s.anime_id),
wg AS (SELECT count(DISTINCT g.anime_id)  AS n FROM catalog.anime_genre  g JOIN a ON a.id = g.anime_id),
wt AS (SELECT count(DISTINCT t.anime_id)  AS n FROM catalog.anime_tag    t JOIN a ON a.id = t.anime_id)
SELECT
  totals.n AS total,
  ws.n AS with_staff,    totals.n - ws.n AS missing_any_staff,
  wd.n AS with_studio,   totals.n - wd.n AS missing_any_studio,
  wg.n AS with_genre,    totals.n - wg.n AS missing_any_genre,
  wt.n AS with_tag,      totals.n - wt.n AS missing_any_tag
FROM totals, ws, wd, wg, wt
```

```sql qual_by_format
SELECT
  format,
  count(*) AS total,
  100.0 * count(*) FILTER (WHERE title_english IS NULL) / count(*) AS pct_miss_en,
  100.0 * count(*) FILTER (WHERE title_native IS NULL) / count(*) AS pct_miss_native,
  100.0 * count(*) FILTER (WHERE NOT has_description) / count(*) AS pct_miss_description,
  100.0 * count(*) FILTER (WHERE cover_image_extra_large IS NULL) / count(*) AS pct_miss_cover,
  100.0 * count(*) FILTER (WHERE episodes IS NULL) / count(*) AS pct_miss_episodes,
  100.0 * count(*) FILTER (WHERE mal_id IS NULL) / count(*) AS pct_miss_mal
FROM catalog.anime
GROUP BY format
ORDER BY total DESC
```

```sql qual_long_tail
WITH a AS (
  SELECT id, title FROM catalog.anime
  WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
)
SELECT
  (title_english IS NULL)::int
+ (title_native IS NULL)::int
+ (NOT has_description)::int
+ (cover_image_extra_large IS NULL)::int
+ (mal_id IS NULL)::int AS missing_fields_count,
  count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY 1
ORDER BY 1
```

## Missing-field counts (anime formats only)

<DataTable data={qual_overall} />

## Relational coverage

<DataTable data={qual_relational} />

## % missing by format

<DataTable data={qual_by_format} />

## How many fields are missing per title

<BarChart data={qual_long_tail} x=missing_fields_count y=n />
