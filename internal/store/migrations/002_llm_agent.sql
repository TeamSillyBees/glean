INSERT INTO topics (id, slug, name, backfill_from)
VALUES (1, 'llm-agent', 'LLM / Agent 知识工程', '2025-01-01');

INSERT INTO source_slots (source, spacing_ms) VALUES
    ('crossref',1000), ('openalex',1000), ('semanticscholar',1100),
    ('dblp',2000), ('acl',1000), ('openreview',1100), ('arxiv',3100);

INSERT INTO venues (id, name, kind) VALUES
    (1, 'ACL', 'conference'), (2, 'EMNLP', 'conference'),
    (3, 'ICLR', 'conference'), (4, 'ESWC', 'conference');
INSERT INTO venues (id, name, kind, issns) VALUES
    (5, 'IEEE Transactions on Knowledge and Data Engineering', 'journal', ARRAY['1041-4347']),
    (6, 'Knowledge-Based Systems', 'journal', ARRAY['0950-7051']),
    (7, 'Expert Systems with Applications', 'journal', ARRAY['0957-4174']),
    (8, 'IEEE Access', 'journal', ARRAY['2169-3536']),
    (9, 'Information Processing & Management', 'journal', ARRAY['0306-4573']);

-- Selectors are source-native. Each edition is an entire, keyword-free catalogue.
INSERT INTO topic_sources (topic_id, source, path_kind, selector, edition_year, venue_id) VALUES
    (1, 'acl', 'volume', '2025.acl-long', 2025, 1),
    (1, 'acl', 'volume', '2025.acl-short', 2025, 1),
    (1, 'acl', 'volume', '2025.findings-acl', 2025, 1),
    (1, 'acl', 'volume', '2025.emnlp-main', 2025, 2),
    (1, 'acl', 'volume', '2025.findings-emnlp', 2025, 2),
    (1, 'acl', 'volume', '2026.acl-long', 2026, 1),
    (1, 'acl', 'volume', '2026.acl-short', 2026, 1),
    (1, 'acl', 'volume', '2026.findings-acl', 2026, 1),
    (1, 'acl', 'volume', '2026.emnlp-main', 2026, 2),
    (1, 'acl', 'volume', '2026.findings-emnlp', 2026, 2),
    (1, 'openreview', 'volume', 'ICLR.cc/2025/Conference', 2025, 3),
    (1, 'dblp', 'volume', 'db/conf/esws/eswc2025-1.bht', 2025, 4),
    (1, 'dblp', 'volume', 'db/conf/esws/eswc2025-2.bht', 2025, 4);

INSERT INTO topic_sources (topic_id, source, path_kind, selector, venue_id)
SELECT 1, s.source, 'issn', issn.value, v.id
FROM venues v CROSS JOIN (VALUES ('crossref'),('openalex')) s(source)
CROSS JOIN LATERAL unnest(v.issns) issn(value) WHERE v.kind='journal';

INSERT INTO topic_sources (topic_id, source, path_kind, selector)
SELECT 1, s.source, 'query', q.term
FROM (VALUES ('crossref'),('openalex')) s(source)
CROSS JOIN (VALUES ('knowledge graph'),('ontology engineering'),('information extraction'),('schema induction')) q(term);
INSERT INTO topic_sources (topic_id, source, path_kind, selector) VALUES
    (1, 'semanticscholar', 'query', '"knowledge graph" | "ontology engineering" | "information extraction" | "schema induction"'),
    (1, 'arxiv', 'query', '(all:"knowledge graph" OR all:"ontology engineering" OR all:"information extraction" OR all:"schema induction")');
