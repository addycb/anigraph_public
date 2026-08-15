---
title: Anigraph Catalog
---

Private catalog reporting. Snapshot built from the live anigraph Postgres + pipeline artifacts. Read-only.

```sql snapshot_summary
SELECT
  (SELECT count(*) FROM catalog.anime) AS titles,
  (SELECT count(*) FROM catalog.anime WHERE format IN ('TV','MOVIE','OVA','ONA','SPECIAL','TV_SHORT','MUSIC')) AS actual_anime,
  (SELECT count(*) FROM catalog.staff) AS staff,
  (SELECT count(*) FROM catalog.studio) AS studios,
  (SELECT count(*) FROM catalog.franchise) AS franchises
```

<BigValue data={snapshot_summary} value=titles title="Titles (all formats)" />
<BigValue data={snapshot_summary} value=actual_anime title="Anime (TV/MOVIE/OVA/ONA/SPECIAL/TV_SHORT/MUSIC)" />
<BigValue data={snapshot_summary} value=staff title="Staff" />
<BigValue data={snapshot_summary} value=studios title="Studios" />
<BigValue data={snapshot_summary} value=franchises title="Franchises" />

## Pages

- [Catalog overview](/catalog-overview)
- [Format × year](/format-and-year)
- [Genre / studio / staff distribution](/genre-studio-staff-distribution)
- [Tag distribution](/tags-distribution)
- [Data quality](/data-quality)
- [Cross-source linkage](/cross-source-linkage)
- [Multilingual title coverage](/multilingual-title-coverage)
- [Embedding rollout](/embedding-rollout)
- [Sakugabooru coverage](/sakugabooru-coverage)
- [Reviews coverage](/reviews-coverage)
- [Staff collaboration](/staff-collaboration-network)
- [Franchise coverage](/franchise-coverage)
- [Cold-catalog detector](/cold-catalog)
- [Wikipedia / Wikidata coverage](/wikipedia-and-wikidata-coverage)
- [Recsys model coverage](/recsys-coverage)
