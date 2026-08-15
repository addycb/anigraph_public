---
title: Tag distribution
---

```sql tag_by_category
SELECT coalesce(category, '(uncategorized)') AS category, count(*) AS n_tags, sum(anime_count) AS total_applications
FROM catalog.tag
GROUP BY 1
ORDER BY total_applications DESC
```

```sql top_tags
SELECT t.name, t.category, count(*) AS n_anime
FROM catalog.anime_tag ant
JOIN catalog.tag t ON t.id = ant.tag_id
GROUP BY t.name, t.category
ORDER BY n_anime DESC
LIMIT 50
```

```sql tag_score_distribution
SELECT score, count(*) AS n
FROM catalog.anime_tag
WHERE score IS NOT NULL
GROUP BY score
ORDER BY score
```

```sql tag_rank_distribution
SELECT rank, count(*) AS n
FROM catalog.anime_tag
WHERE rank IS NOT NULL
GROUP BY rank
ORDER BY rank
```

```sql tags_per_anime
WITH per AS (SELECT anime_id, count(*) AS n FROM catalog.anime_tag GROUP BY anime_id)
SELECT
  CASE
    WHEN n < 5 THEN '0-4'
    WHEN n < 10 THEN '5-9'
    WHEN n < 20 THEN '10-19'
    WHEN n < 50 THEN '20-49'
    ELSE '50+'
  END AS bucket,
  count(*) AS anime
FROM per
GROUP BY 1
ORDER BY min(n)
```

## Tags by category

<DataTable data={tag_by_category} />

## Top tags

<DataTable data={top_tags} />

## Tag-score distribution (anilist 0–100 score)

<BarChart data={tag_score_distribution} x=score y=n />

## Tags per anime

<BarChart data={tags_per_anime} x=bucket y=anime sort=false />
