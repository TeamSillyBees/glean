ALTER TABLE topic_sources DROP CONSTRAINT topic_sources_path_kind_check;
ALTER TABLE topic_sources ADD CHECK(path_kind IN ('query','issn','volume','doi'));
INSERT INTO source_slots(source,spacing_ms) VALUES('pubmed',500),('europepmc',1000),('unpaywall',1000) ON CONFLICT DO NOTHING;
INSERT INTO venues(id,name,kind,issns) VALUES
 (10,'EACL','conference','{}'),(11,'CIKM','conference','{}'),(12,'ASE','conference','{}'),(13,'NeurIPS','conference','{}'),
 (14,'AAAI','conference','{}'),(15,'KDD','conference','{}'),(16,'WWW','conference','{}'),
 (17,'Neurocomputing','journal',ARRAY['0925-2312']),(18,'Engineering Applications of Artificial Intelligence','journal',ARRAY['0952-1976']),
 (19,'ACM Transactions on Software Engineering and Methodology','journal',ARRAY['1049-331X']);
INSERT INTO topic_sources(topic_id,source,path_kind,selector,venue_id,edition_year,update_clock)
 SELECT 1,src,'volume',replace(replace(pattern,'YYYY',y::text),'eswc2026','esws2026'),venue,y,'edition' FROM (VALUES (2025),(2026)) years(y)
 CROSS JOIN (VALUES ('dblp','db/conf/cikm/cikmYYYY.bht',11),('dblp','db/conf/kbse/aseYYYY.bht',12),
 ('openreview','NeurIPS.cc/YYYY/Conference',13),('dblp','db/conf/aaai/aaaiYYYY.bht',14),
 ('dblp','db/conf/kdd/kddYYYY-1.bht',15),('dblp','db/conf/kdd/kddYYYY-2.bht',15),('dblp','db/conf/www/wwwYYYY.bht',16),
 ('openreview','ICLR.cc/YYYY/Conference',3),('dblp','db/conf/esws/eswcYYYY-1.bht',4),('dblp','db/conf/esws/eswcYYYY-2.bht',4)) v(src,pattern,venue)
 ON CONFLICT DO NOTHING;
INSERT INTO topic_sources(topic_id,source,path_kind,selector,venue_id,edition_year,update_clock) VALUES
 (1,'acl','volume','2026.eacl-long',10,2026,'edition'),(1,'acl','volume','2026.eacl-short',10,2026,'edition'),(1,'acl','volume','2026.findings-eacl',10,2026,'edition');
INSERT INTO topic_sources(topic_id,source,path_kind,selector,venue_id,update_clock)
 SELECT 1,src,'issn',issns[1],id,CASE WHEN src='crossref' THEN 'updated' ELSE 'published' END FROM venues CROSS JOIN(VALUES('crossref'),('openalex')) s(src) WHERE id BETWEEN 17 AND 19;

WITH old AS (UPDATE topic_sources SET enabled=false WHERE topic_id=1 AND path_kind='query' AND
 ((source IN ('crossref','openalex') AND selector IN ('knowledge graph','ontology engineering','information extraction','schema induction'))
 OR (source='semanticscholar' AND selector='"knowledge graph" | "ontology engineering" | "information extraction" | "schema induction"')
 OR (source='arxiv' AND selector='(all:"knowledge graph" OR all:"ontology engineering" OR all:"information extraction" OR all:"schema induction")'))
 RETURNING topic_id,source,path_kind,selector)
 UPDATE jobs j SET status='paused',claim_id=NULL,lease_until=NULL,last_error='旧检索式已停用，请安排新的主题检索' FROM crawl_checkpoints c JOIN old USING(topic_id,source,path_kind,selector)
 WHERE j.checkpoint_id=c.id AND j.status IN ('queued','running','failed');
INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock)
 SELECT 1,'crossref','query',model||' '||task,'updated'
 FROM (VALUES ('large language model'),('LLM'),('language agent')) a(model)
 CROSS JOIN (VALUES ('knowledge graph'),('ontology engineering'),('information extraction'),('schema induction')) b(task);
INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock,enabled) VALUES
 (1,'openalex','query','("large language model" OR LLM OR "language agent") AND ("knowledge graph" OR ontology OR "information extraction" OR "schema induction")','published',true),
 (1,'semanticscholar','query','("large language model" | LLM | "language agent") + ("knowledge graph" | ontology | "information extraction" | "schema induction")','published',true),
 (1,'arxiv','query','(all:"large language model" OR all:LLM OR all:"language agent") AND (all:"knowledge graph" OR all:ontology OR all:"information extraction" OR all:"schema induction")','updated',true),
 (1,'pubmed','query','("large language model"[tiab] OR LLM[tiab] OR "language agent"[tiab]) AND ("knowledge graph"[tiab] OR ontology[tiab] OR "information extraction"[tiab] OR "schema induction"[tiab])','updated',false),
 (1,'europepmc','query','(TITLE_ABS:"large language model" OR TITLE_ABS:LLM OR TITLE_ABS:"language agent") AND (TITLE_ABS:"knowledge graph" OR TITLE_ABS:ontology OR TITLE_ABS:"information extraction" OR TITLE_ABS:"schema induction")','updated',false),
 (1,'unpaywall','doi','*','updated',false);
