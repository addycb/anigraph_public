---
title: Catalog overview
---

```sql by_format
SELECT format, count(*) AS n
FROM catalog.anime
GROUP BY format
ORDER BY n DESC
```

```sql by_year
SELECT season_year AS year, count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
  AND season_year IS NOT NULL
GROUP BY season_year
ORDER BY year
```

```sql by_country
SELECT coalesce(country_of_origin, '(unknown)') AS country, count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY 1
ORDER BY n DESC
LIMIT 20
```

```sql by_status
SELECT coalesce(status, '(unknown)') AS status, count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY 1
ORDER BY n DESC
```

```sql growth
SELECT date_trunc('month', created_at) AS month, count(*) AS n
FROM catalog.anime
WHERE created_at IS NOT NULL
GROUP BY month
ORDER BY month
```

```sql adult_split
SELECT is_adult, count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
GROUP BY is_adult
```

## Format mix

<BarChart data={by_format} x=format y=n sort=false />

The catalog includes MANGA / NOVEL / ONE_SHOT rows alongside actual anime. Subsequent pages filter to anime formats unless noted.

## Titles by release year

<LineChart data={by_year} x=year y=n />

## Top countries of origin

<BarChart data={by_country} x=country y=n sort=false />

## Status distribution

<BarChart data={by_status} x=status y=n />

## Adult split

<BarChart data={adult_split} x=is_adult y=n />

## Ingestion growth (by `created_at`)

<LineChart data={growth} x=month y=n />

> `anime.updated_at` is 100% NULL in the snapshot; this chart measures ingestion, not modification.
