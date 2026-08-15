---
title: Sakugabooru coverage
---

```sql anime_coverage
WITH a AS (SELECT id, sakugabooru_clip_count FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE sakugabooru_clip_count > 0) AS with_any_clip,
  100.0 * count(*) FILTER (WHERE sakugabooru_clip_count > 0) / count(*) AS pct_with_clip,
  avg(sakugabooru_clip_count) AS avg_clips,
  median(sakugabooru_clip_count) AS median_clips,
  max(sakugabooru_clip_count) AS max_clips
FROM a
```

```sql clips_per_anime_bucket
WITH a AS (SELECT sakugabooru_clip_count AS n FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  CASE
    WHEN n = 0 THEN '0'
    WHEN n BETWEEN 1 AND 5 THEN '1-5'
    WHEN n BETWEEN 6 AND 20 THEN '6-20'
    WHEN n BETWEEN 21 AND 100 THEN '21-100'
    ELSE '100+'
  END AS bucket,
  count(*) AS anime
FROM a
GROUP BY 1
ORDER BY min(n)
```

```sql staff_coverage
SELECT
  (SELECT count(*) FROM catalog.staff) AS total_staff,
  (SELECT count(DISTINCT staff_id) FROM catalog.staff_sakugabooru_post) AS staff_with_clip
```

```sql post_source_split
SELECT coalesce(file_ext, '(none)') AS ext, count(*) AS n
FROM catalog.sakugabooru_post
GROUP BY 1
ORDER BY n DESC
```

## Anime coverage

<DataTable data={anime_coverage} />

## Clips per anime

<BarChart data={clips_per_anime_bucket} x=bucket y=anime sort=false />

## Staff coverage

<DataTable data={staff_coverage} />

## Sakugabooru posts by file extension

<BarChart data={post_source_split} x=ext y=n />

