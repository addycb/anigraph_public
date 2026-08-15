---
title: Embedding rollout
---

```sql totals
WITH a AS (SELECT id, format FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  (SELECT count(*) FROM a) AS total,
  (SELECT count(DISTINCT anime_id) FROM catalog.description_vector dv JOIN a ON a.id = dv.anime_id) AS has_description_vector,
  (SELECT count(DISTINCT anime_id) FROM catalog.description_vector dv JOIN a ON a.id = dv.anime_id WHERE dv.has_axis_vector) AS has_axis_vector,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_tag_vector_ids v JOIN a ON a.id = v.anime_id) AS has_tag_vector,
  (SELECT count(DISTINCT anime_id) FROM catalog.anime_op_embedding op JOIN a ON a.id = op.anime_id) AS has_op_embedding,
  (SELECT count(DISTINCT anime_id) FROM catalog.cf_item_embedding_ids v JOIN a ON a.id = v.anime_id) AS has_cf_embedding,
  (SELECT count(DISTINCT anime_id) FROM catalog.omega_item_embedding_ids v JOIN a ON a.id = v.anime_id) AS has_omega_embedding,
  (SELECT count(DISTINCT anime_id) FROM catalog.ultragcn_item_embedding_ids v JOIN a ON a.id = v.anime_id) AS has_ultragcn_embedding
```

```sql by_format
WITH a AS (SELECT id, format FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  a.format,
  count(*) AS total,
  100.0 * count(*) FILTER (WHERE dv.anime_id IS NOT NULL) / count(*) AS pct_desc,
  100.0 * count(*) FILTER (WHERE atv.anime_id IS NOT NULL) / count(*) AS pct_tagvec,
  100.0 * count(*) FILTER (WHERE op.anime_id IS NOT NULL) / count(*) AS pct_op,
  100.0 * count(*) FILTER (WHERE cf.anime_id IS NOT NULL) / count(*) AS pct_cf,
  100.0 * count(*) FILTER (WHERE og.anime_id IS NOT NULL) / count(*) AS pct_omega,
  100.0 * count(*) FILTER (WHERE u.anime_id  IS NOT NULL) / count(*) AS pct_ultragcn
FROM a
LEFT JOIN catalog.description_vector dv ON dv.anime_id = a.id
LEFT JOIN catalog.anime_tag_vector_ids atv ON atv.anime_id = a.id
LEFT JOIN (SELECT DISTINCT anime_id FROM catalog.anime_op_embedding) op ON op.anime_id = a.id
LEFT JOIN catalog.cf_item_embedding_ids cf ON cf.anime_id = a.id
LEFT JOIN catalog.omega_item_embedding_ids og ON og.anime_id = a.id
LEFT JOIN catalog.ultragcn_item_embedding_ids u ON u.anime_id = a.id
GROUP BY a.format
ORDER BY total DESC
```

```sql model_overlap
WITH a AS (SELECT id FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')),
flags AS (
  SELECT a.id,
         (dv.anime_id IS NOT NULL)::int AS desc_vec,
         (atv.anime_id IS NOT NULL)::int AS tag_vec,
         (op.anime_id IS NOT NULL)::int AS op_emb,
         (cf.anime_id IS NOT NULL)::int AS cf_emb,
         (og.anime_id IS NOT NULL)::int AS omega_emb,
         (u.anime_id IS NOT NULL)::int AS ultragcn_emb
  FROM a
  LEFT JOIN catalog.description_vector dv ON dv.anime_id = a.id
  LEFT JOIN catalog.anime_tag_vector_ids atv ON atv.anime_id = a.id
  LEFT JOIN (SELECT DISTINCT anime_id FROM catalog.anime_op_embedding) op ON op.anime_id = a.id
  LEFT JOIN catalog.cf_item_embedding_ids cf ON cf.anime_id = a.id
  LEFT JOIN catalog.omega_item_embedding_ids og ON og.anime_id = a.id
  LEFT JOIN catalog.ultragcn_item_embedding_ids u ON u.anime_id = a.id
)
SELECT desc_vec + tag_vec + op_emb + cf_emb + omega_emb + ultragcn_emb AS models_present, count(*) AS anime
FROM flags
GROUP BY 1
ORDER BY 1
```

## Embedding coverage totals

<DataTable data={totals} />

## % coverage by format and model

<DataTable data={by_format} />

## How many embedding models per title

<BarChart data={model_overlap} x=models_present y=anime />
