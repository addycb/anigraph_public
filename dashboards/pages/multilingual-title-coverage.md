---
title: Multilingual title coverage
---

```sql title_counts
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  (title_english IS NOT NULL)::int
+ (title_romaji  IS NOT NULL)::int
+ (title_native  IS NOT NULL)::int
+ (title_ja      IS NOT NULL)::int AS n_titles,
  count(*) AS anime
FROM a
GROUP BY 1
ORDER BY 1
```

```sql by_language
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE title_english IS NOT NULL) AS has_english,
  count(*) FILTER (WHERE title_romaji  IS NOT NULL) AS has_romaji,
  count(*) FILTER (WHERE title_native  IS NOT NULL) AS has_native,
  count(*) FILTER (WHERE title_ja      IS NOT NULL) AS has_japanese,
  100.0 * count(*) FILTER (WHERE title_english IS NOT NULL) / count(*) AS pct_english,
  100.0 * count(*) FILTER (WHERE title_romaji  IS NOT NULL) / count(*) AS pct_romaji,
  100.0 * count(*) FILTER (WHERE title_native  IS NOT NULL) / count(*) AS pct_native,
  100.0 * count(*) FILTER (WHERE title_ja      IS NOT NULL) / count(*) AS pct_japanese
FROM a
```

```sql by_country
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  coalesce(country_of_origin, '(unknown)') AS country,
  count(*) AS total,
  100.0 * count(*) FILTER (WHERE title_english IS NOT NULL) / count(*) AS pct_english,
  100.0 * count(*) FILTER (WHERE title_native  IS NOT NULL) / count(*) AS pct_native
FROM a
GROUP BY 1
ORDER BY total DESC
LIMIT 15
```

```sql synonyms_bucket
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  CASE
    WHEN synonyms IS NULL OR len(synonyms) = 0 THEN '0'
    WHEN len(synonyms) BETWEEN 1 AND 2 THEN '1-2'
    WHEN len(synonyms) BETWEEN 3 AND 5 THEN '3-5'
    WHEN len(synonyms) BETWEEN 6 AND 10 THEN '6-10'
    ELSE '10+'
  END AS bucket,
  count(*) AS anime
FROM a
GROUP BY 1
ORDER BY min(coalesce(len(synonyms),0))
```

## Number of title fields populated per anime

<BarChart data={title_counts} x=n_titles y=anime />

## Per-language presence

<DataTable data={by_language} />

## English/native coverage by country of origin (top 15)

<DataTable data={by_country} />

## Synonyms-array length distribution

<BarChart data={synonyms_bucket} x=bucket y=anime sort=false />
