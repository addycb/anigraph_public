---
title: Format × year
---

```sql heatmap
SELECT season_year AS year, format, count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
  AND season_year BETWEEN 1960 AND 2030
GROUP BY 1, 2
ORDER BY 1, 2
```

```sql score_by_cell
SELECT season_year AS year, format,
       avg(mean_score) AS avg_score,
       avg(popularity) AS avg_pop,
       count(*) AS n
FROM catalog.anime
WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
  AND season_year BETWEEN 1990 AND 2030
GROUP BY 1, 2
ORDER BY 1, 2
```

```sql top3_genres_by_year
WITH anime_anime AS (
  SELECT id, season_year
  FROM catalog.anime
  WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
    AND season_year BETWEEN 2000 AND 2030
),
ag AS (
  SELECT a.season_year AS year, g.name AS genre, count(*) AS n
  FROM anime_anime a
  JOIN catalog.anime_genre ag ON ag.anime_id = a.id
  JOIN catalog.genre g ON g.id = ag.genre_id
  GROUP BY 1, 2
),
ranked AS (
  SELECT year, genre, n,
         row_number() OVER (PARTITION BY year ORDER BY n DESC) AS rk
  FROM ag
)
SELECT year, genre, n
FROM ranked
WHERE rk <= 3
ORDER BY year, rk
```

## Title count: year × format

<DataTable data={heatmap} />

## Avg score and popularity by year × format

<DataTable data={score_by_cell} />

## Top 3 genres per year (since 2000)

<DataTable data={top3_genres_by_year} groupBy=year />
