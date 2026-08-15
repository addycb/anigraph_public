---
title: Reviews coverage
---

```sql totals
SELECT
  (SELECT count(*) FROM catalog.anime_review) AS reviews,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_review) AS distinct_anime,
  (SELECT count(*) FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')) AS total_anime
```

```sql by_source
SELECT source, count(*) AS reviews, count(DISTINCT anime_id) AS distinct_anime, avg(score) AS avg_score
FROM catalog.anime_review
GROUP BY source
ORDER BY reviews DESC
```

```sql reviews_per_anime_bucket
WITH per AS (
  SELECT anime_id, count(*) AS n
  FROM catalog.anime_review GROUP BY anime_id
), all_a AS (
  SELECT id FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
), joined AS (
  SELECT coalesce(per.n, 0) AS n FROM all_a LEFT JOIN per ON per.anime_id = all_a.id
)
SELECT
  CASE
    WHEN n = 0 THEN '0'
    WHEN n BETWEEN 1 AND 5 THEN '1-5'
    WHEN n BETWEEN 6 AND 20 THEN '6-20'
    WHEN n BETWEEN 21 AND 100 THEN '21-100'
    ELSE '100+'
  END AS bucket,
  count(*) AS anime
FROM joined
GROUP BY 1
ORDER BY min(n)
```

```sql over_time
SELECT date_trunc('month', review_date) AS month, source, count(*) AS reviews
FROM catalog.anime_review
WHERE review_date IS NOT NULL
GROUP BY 1, 2
ORDER BY 1
```

```sql score_distribution
SELECT source, score, count(*) AS n
FROM catalog.anime_review
WHERE score IS NOT NULL
GROUP BY source, score
ORDER BY source, score
```

```sql text_length_distribution
SELECT
  CASE
    WHEN review_text_len < 100 THEN '<100'
    WHEN review_text_len < 500 THEN '100-499'
    WHEN review_text_len < 2000 THEN '500-1999'
    WHEN review_text_len < 10000 THEN '2000-9999'
    ELSE '10000+'
  END AS bucket,
  count(*) AS n
FROM catalog.anime_review
GROUP BY 1
ORDER BY min(review_text_len)
```

## Totals

<DataTable data={totals} />

## By source

<DataTable data={by_source} />

## Reviews per anime (including zero-review anime)

<BarChart data={reviews_per_anime_bucket} x=bucket y=anime sort=false />

## Reviews over time

<LineChart data={over_time} x=month y=reviews series=source />

## Score distribution by source

<BarChart data={score_distribution} x=score y=n series=source type=grouped />

## Review text length distribution

<BarChart data={text_length_distribution} x=bucket y=n sort=false />
