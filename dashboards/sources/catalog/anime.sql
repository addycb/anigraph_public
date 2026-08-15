SELECT * REPLACE (from_json(synonyms, '["VARCHAR"]') AS synonyms)
FROM read_parquet('./data/pg/anime.parquet')
