---
title: Genre / studio / staff distribution
---

```sql genre_dist
SELECT g.name AS genre, count(DISTINCT ag.anime_id) AS n
FROM catalog.anime_genre ag
JOIN catalog.genre g ON g.id = ag.genre_id
JOIN catalog.anime a ON a.id = ag.anime_id
WHERE a.format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY g.name
ORDER BY n DESC
```

```sql studio_dist
SELECT s.name AS studio, count(DISTINCT ast.anime_id) AS n
FROM catalog.anime_studio ast
JOIN catalog.studio s ON s.id = ast.studio_id
JOIN catalog.anime a ON a.id = ast.anime_id
WHERE a.format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY s.name
ORDER BY n DESC
```

```sql studio_main_only
SELECT s.name AS studio, count(DISTINCT ast.anime_id) AS n
FROM catalog.anime_studio ast
JOIN catalog.studio s ON s.id = ast.studio_id
JOIN catalog.anime a ON a.id = ast.anime_id
WHERE a.format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
  AND ast.is_main
GROUP BY s.name
ORDER BY n DESC
LIMIT 50
```

```sql studio_long_tail_bucket
WITH per_studio AS (
  SELECT studio_id, count(DISTINCT anime_id) AS n
  FROM catalog.anime_studio
  GROUP BY studio_id
)
SELECT
  CASE
    WHEN n = 1 THEN '1'
    WHEN n BETWEEN 2 AND 5 THEN '2-5'
    WHEN n BETWEEN 6 AND 20 THEN '6-20'
    WHEN n BETWEEN 21 AND 100 THEN '21-100'
    ELSE '100+'
  END AS bucket,
  count(*) AS studios
FROM per_studio
GROUP BY 1
ORDER BY min(n)
```

```sql staff_by_occupation
WITH exploded AS (
  SELECT id, unnest(string_split(primary_occupations, ',')) AS occupation
  FROM catalog.staff
  WHERE primary_occupations IS NOT NULL
)
SELECT occupation, count(*) AS n
FROM exploded
GROUP BY occupation
ORDER BY n DESC
LIMIT 40
```

```sql staff_credits_distribution
WITH per_staff AS (
  SELECT staff_id, count(*) AS credits
  FROM catalog.anime_staff
  GROUP BY staff_id
)
SELECT
  CASE
    WHEN credits = 1 THEN '1'
    WHEN credits BETWEEN 2 AND 5 THEN '2-5'
    WHEN credits BETWEEN 6 AND 20 THEN '6-20'
    WHEN credits BETWEEN 21 AND 100 THEN '21-100'
    ELSE '100+'
  END AS bucket,
  count(*) AS staff
FROM per_staff
GROUP BY 1
ORDER BY min(credits)
```

```sql staff_by_role
WITH exploded AS (
  SELECT staff_id, unnest(string_split(role, ',')) AS role
  FROM catalog.anime_staff
  WHERE role IS NOT NULL
)
SELECT role, count(*) AS credits, count(DISTINCT staff_id) AS distinct_staff
FROM exploded
GROUP BY role
ORDER BY credits DESC
LIMIT 40
```

## Genre distribution

<BarChart data={genre_dist} x=genre y=n sort=false swapXY=true />

## Studio output — top 50 by main-studio credits

<BarChart data={studio_main_only} x=studio y=n sort=false swapXY=true />

## Studio long tail

<BarChart data={studio_long_tail_bucket} x=bucket y=studios sort=false />

## Staff by primary occupation

<BarChart data={staff_by_occupation} x=occupation y=n sort=false swapXY=true />

## Staff credit distribution (long tail)

<BarChart data={staff_credits_distribution} x=bucket y=staff sort=false />

## Top roles by credit count

<DataTable data={staff_by_role} />
