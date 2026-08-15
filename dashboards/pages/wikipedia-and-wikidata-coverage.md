---
title: Wikipedia & Wikidata coverage
---

```sql anime_coverage
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE has_wikipedia_en) AS has_wp_en,
  count(*) FILTER (WHERE has_wikipedia_ja) AS has_wp_ja,
  count(*) FILTER (WHERE wikidata_qid IS NOT NULL) AS has_wikidata,
  100.0 * count(*) FILTER (WHERE has_wikipedia_en) / count(*) AS pct_wp_en,
  100.0 * count(*) FILTER (WHERE has_wikipedia_ja) / count(*) AS pct_wp_ja,
  100.0 * count(*) FILTER (WHERE wikidata_qid IS NOT NULL) / count(*) AS pct_wikidata
FROM a
```

```sql anime_coverage_by_country
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT
  coalesce(country_of_origin, '(unknown)') AS country,
  count(*) AS total,
  100.0 * count(*) FILTER (WHERE has_wikipedia_en) / count(*) AS pct_wp_en,
  100.0 * count(*) FILTER (WHERE has_wikipedia_ja) / count(*) AS pct_wp_ja,
  100.0 * count(*) FILTER (WHERE wikidata_qid IS NOT NULL) / count(*) AS pct_wikidata
FROM a
GROUP BY 1
ORDER BY total DESC
LIMIT 15
```

```sql studio_coverage
SELECT
  count(*) AS total,
  count(*) FILTER (WHERE has_wikipedia_en) AS has_wp_en,
  count(*) FILTER (WHERE has_wikipedia_ja) AS has_wp_ja,
  count(*) FILTER (WHERE wikidata_qid IS NOT NULL) AS has_wikidata,
  count(*) FILTER (WHERE has_website) AS has_website,
  count(*) FILTER (WHERE has_twitter) AS has_twitter,
  count(*) FILTER (WHERE has_youtube) AS has_youtube
FROM catalog.studio
```

```sql wp_combo
WITH a AS (SELECT * FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC'))
SELECT has_wikipedia_en AS wp_en, has_wikipedia_ja AS wp_ja, (wikidata_qid IS NOT NULL) AS wd, count(*) AS n
FROM a
GROUP BY 1, 2, 3
ORDER BY n DESC
```

## Anime coverage

<DataTable data={anime_coverage} />

## Anime coverage by country (top 15)

<DataTable data={anime_coverage_by_country} />

## Studio coverage (Wikipedia/Wikidata + socials)

<DataTable data={studio_coverage} />

## Wikipedia × Wikidata combinations

<DataTable data={wp_combo} />
