UPDATE studio
SET
    wikidata_qid = 'Q111450707',
    wikipedia_en = 'https://en.wikipedia.org/wiki/Sunrise_(studio)',
    wikipedia_content_html = NULL
WHERE lower(name) = 'sunrise'
  AND (wikidata_qid IS NULL OR wikidata_qid = '' OR wikidata_qid = 'Q672648');
