---
title: Recsys model coverage
---

```sql totals
WITH a AS (SELECT id FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  (SELECT count(*) FROM a) AS total_anime,
  (SELECT count(DISTINCT anime_id) FROM catalog.cf_item_embedding_ids c JOIN a ON a.id = c.anime_id) AS cf_covered,
  (SELECT count(DISTINCT anime_id) FROM catalog.omega_item_embedding_ids o JOIN a ON a.id = o.anime_id) AS omega_covered,
  (SELECT count(DISTINCT anime_id) FROM catalog.ultragcn_item_embedding_ids u JOIN a ON a.id = u.anime_id) AS ultragcn_covered,
  (SELECT count(*) FROM catalog.recsys_item_index) AS index_rows,
  (SELECT count(*) FROM catalog.recsys_clusters_omega) AS omega_cluster_rows,
  (SELECT count(*) FROM catalog.recsys_cluster_recommendations) AS rec_rows
```

```sql omega_cluster_sizes
SELECT cluster_id, count(*) AS items
FROM catalog.recsys_clusters_omega
GROUP BY cluster_id
ORDER BY items DESC
LIMIT 50
```

```sql omega_cluster_size_bucket
WITH per AS (SELECT cluster_id, count(*) AS n FROM catalog.recsys_clusters_omega GROUP BY cluster_id)
SELECT
  CASE
    WHEN n < 5 THEN '<5'
    WHEN n < 20 THEN '5-19'
    WHEN n < 50 THEN '20-49'
    WHEN n < 200 THEN '50-199'
    ELSE '200+'
  END AS bucket,
  count(*) AS clusters
FROM per
GROUP BY 1
ORDER BY min(n)
```

```sql similarity_table_coverage
WITH a AS (SELECT id FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  (SELECT count(*) FROM a) AS total,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_similar_op_ids s JOIN a ON a.id = s.anime_id) AS similar_op_covered,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_similar_description_ids s JOIN a ON a.id = s.anime_id) AS similar_desc_covered,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_recommendation_counts c JOIN a ON a.id = c.anime_id) AS has_recs
```

## Coverage totals

<DataTable data={totals} />

## OmegaSVD cluster sizes — top 50

<BarChart data={omega_cluster_sizes} x=cluster_id y=items />

## OmegaSVD cluster-size distribution

<BarChart data={omega_cluster_size_bucket} x=bucket y=clusters sort=false />

## Similarity-table coverage

<DataTable data={similarity_table_coverage} />
