-- Databases that a main of late December 2026 made have filings without the mark that counts them.

UPDATE filings f SET several = true FROM (SELECT tenant, namespace, taxonomy_id, doc_id FROM filings
  GROUP BY tenant, namespace, taxonomy_id, doc_id HAVING count(*) > 1) d
  WHERE f.tenant = d.tenant AND f.namespace = d.namespace AND f.taxonomy_id = d.taxonomy_id AND f.doc_id = d.doc_id;
