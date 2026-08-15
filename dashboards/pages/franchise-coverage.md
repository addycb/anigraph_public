---
title: Franchise coverage
---

```sql totals
SELECT
  (SELECT count(*) FROM catalog.franchise) AS franchises,
  (SELECT count(DISTINCT franchise_id) FROM catalog.anime WHERE franchise_id IS NOT NULL) AS franchises_with_anime,
  (SELECT count(*) FROM catalog.anime WHERE franchise_id IS NOT NULL AND format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')) AS anime_in_franchise,
  (SELECT count(*) FROM catalog.anime WHERE franchise_id IS NULL AND format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')) AS anime_no_franchise
```

```sql per_franchise_bucket
WITH per AS (
  SELECT franchise_id, count(*) AS n
  FROM catalog.anime
  WHERE franchise_id IS NOT NULL AND format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
  GROUP BY franchise_id
)
SELECT
  CASE
    WHEN n = 1 THEN '1'
    WHEN n BETWEEN 2 AND 3 THEN '2-3'
    WHEN n BETWEEN 4 AND 10 THEN '4-10'
    WHEN n BETWEEN 11 AND 30 THEN '11-30'
    ELSE '30+'
  END AS bucket,
  count(*) AS franchises
FROM per
GROUP BY 1
ORDER BY min(n)
```

```sql biggest_franchises
SELECT f.title AS franchise, count(*) AS titles
FROM catalog.anime a
JOIN catalog.franchise f ON f.id = a.franchise_id
WHERE a.format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY f.title
ORDER BY titles DESC
LIMIT 30
```

```sql relation_type_breakdown
SELECT relation_type, count(*) AS edges
FROM catalog.anime_relation
GROUP BY relation_type
ORDER BY edges DESC
```

```sql titles_without_franchise_by_format
SELECT format,
       count(*) AS total,
       count(*) FILTER (WHERE franchise_id IS NULL) AS no_franchise,
       100.0 * count(*) FILTER (WHERE franchise_id IS NULL) / count(*) AS pct_no_franchise
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY format
ORDER BY total DESC
```

## Totals

<DataTable data={totals} />

## Franchise size distribution

<BarChart data={per_franchise_bucket} x=bucket y=franchises sort=false />

## Biggest franchises

<BarChart data={biggest_franchises} x=franchise y=titles sort=false swapXY=true />

## Anime-relation edges by type

<BarChart data={relation_type_breakdown} x=relation_type y=edges sort=false swapXY=true />

## Titles without a franchise, by format

<DataTable data={titles_without_franchise_by_format} />
