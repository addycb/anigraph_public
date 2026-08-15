---
title: Staff collaboration
---

```sql top_by_role
WITH exploded AS (
  SELECT staff_id, unnest(string_split(role, ',')) AS role
  FROM catalog.anime_staff
  WHERE role IS NOT NULL
)
SELECT e.role, s.name_en AS staff, count(*) AS credits
FROM exploded e
JOIN catalog.staff s ON s.staff_id = e.staff_id
WHERE e.role IN (
  'Director', 'Original Creator', 'Series Composition', 'Original Character Design',
  'Character Design', 'Music', 'Storyboard', 'Animation Director', 'Producer', 'Script'
)
GROUP BY 1, 2
QUALIFY row_number() OVER (PARTITION BY e.role ORDER BY credits DESC) <= 10
ORDER BY e.role, credits DESC
```

```sql top_directors
WITH directors AS (
  SELECT DISTINCT staff_id, anime_id
  FROM catalog.anime_staff
  WHERE list_contains(string_split(role, ','), 'Director')
)
SELECT s.name_en AS director, count(*) AS titles
FROM directors d
JOIN catalog.staff s ON s.staff_id = d.staff_id
GROUP BY s.name_en
ORDER BY titles DESC
LIMIT 30
```

```sql top_staff_pairs
-- A pair with ≥10 shared titles requires BOTH staff to have ≥10 credits
-- individually, so pre-filter to the "prolific" set (~19k of 138k staff)
-- before the self-join. Names are joined once at the end on top 50 only.
WITH prolific AS (
  SELECT staff_id
  FROM catalog.anime_staff
  GROUP BY staff_id
  HAVING count(*) >= 10
),
credits AS (
  SELECT s.anime_id, s.staff_id
  FROM catalog.anime_staff s
  JOIN prolific p ON p.staff_id = s.staff_id
),
pair_counts AS (
  SELECT c1.staff_id AS sid_a, c2.staff_id AS sid_b, count(*) AS shared_titles
  FROM credits c1
  JOIN credits c2 ON c1.anime_id = c2.anime_id AND c1.staff_id < c2.staff_id
  GROUP BY 1, 2
  HAVING count(*) >= 10
)
SELECT s1.name_en AS staff_a, s2.name_en AS staff_b, p.shared_titles
FROM pair_counts p
JOIN catalog.staff s1 ON s1.staff_id = p.sid_a
JOIN catalog.staff s2 ON s2.staff_id = p.sid_b
ORDER BY p.shared_titles DESC
LIMIT 50
```

```sql top_studio_pairs
WITH pairs AS (
  SELECT
    s1.anime_id,
    s1.studio_id AS sid_a,
    s2.studio_id AS sid_b
  FROM catalog.anime_studio s1
  JOIN catalog.anime_studio s2 ON s1.anime_id = s2.anime_id AND s1.studio_id < s2.studio_id
  JOIN catalog.anime a ON a.id = s1.anime_id AND a.format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')
)
SELECT
  st1.name AS studio_a,
  st2.name AS studio_b,
  count(*) AS shared_titles
FROM pairs p
JOIN catalog.studio st1 ON st1.id = p.sid_a
JOIN catalog.studio st2 ON st2.id = p.sid_b
GROUP BY 1, 2
ORDER BY shared_titles DESC
LIMIT 50
```

```sql most_connected_studios
WITH pairs AS (
  SELECT
    s1.studio_id AS sid_a,
    s2.studio_id AS sid_b
  FROM catalog.anime_studio s1
  JOIN catalog.anime_studio s2 ON s1.anime_id = s2.anime_id AND s1.studio_id <> s2.studio_id
)
SELECT st.name AS studio, count(DISTINCT sid_b) AS distinct_collaborators
FROM pairs p
JOIN catalog.studio st ON st.id = p.sid_a
GROUP BY st.name
ORDER BY distinct_collaborators DESC
LIMIT 30
```

## Top staff by selected role

<DataTable data={top_by_role} groupBy=role />

## Top directors

<DataTable data={top_directors} />

## Top co-credited staff pairs (≥10 shared titles)

<DataTable data={top_staff_pairs} />

## Top studio collaboration pairs

<DataTable data={top_studio_pairs} />

## Most-connected studios

<BarChart data={most_connected_studios} x=studio y=distinct_collaborators sort=false swapXY=true />
