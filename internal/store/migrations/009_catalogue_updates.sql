-- Migrate observations and interrupted work created by the first collection schema.
UPDATE jobs j SET status='queued',attempts=0,run_after=now(),last_error='等待复查尚未发布的会议卷'
 FROM crawl_checkpoints c WHERE c.id=j.checkpoint_id AND c.path_kind='volume' AND j.status='failed'
 AND j.last_error='来源返回 HTTP 404';

ALTER TABLE topic_sources DROP CONSTRAINT topic_sources_path_kind_check;
ALTER TABLE topic_sources ADD CHECK(path_kind IN ('query','issn','volume','doi','oai'));
INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock) VALUES(1,'arxiv','oai','tracked-preprints','updated');
UPDATE source_observations SET fields=fields || jsonb_build_object('license','https://creativecommons.org/publicdomain/zero/1.0/')
 WHERE source='arxiv' AND fields ? 'abstract';
UPDATE source_observations SET fields=fields || jsonb_build_object('license','https://creativecommons.org/licenses/by/4.0/')
 WHERE source='acl' AND source_key ~ '^20(1[6-9]|[2-9][0-9])[.](acl-|emnlp-|eacl-|findings-(acl|emnlp|eacl)[.])' AND fields ? 'abstract';
UPDATE jobs j SET status='paused',claim_id=NULL,lease_until=NULL,last_error='已改用固定会议卷范围，请重新安排增量'
 FROM crawl_checkpoints c WHERE c.id=j.checkpoint_id AND c.mode='incremental' AND c.path_kind='volume'
 AND (extract(doy FROM c.window_from)<>1 OR to_char(c.window_to,'MM-DD')<>'12-31') AND j.status IN ('queued','running','failed');
SELECT glean_refresh_paper(id) FROM papers WHERE merged_into IS NULL;
CREATE FUNCTION glean_publication_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.changed_at=clock_timestamp();
    RETURN NEW;
END $$;
CREATE TRIGGER publication_changed BEFORE UPDATE OF publication_status ON papers FOR EACH ROW
 WHEN (OLD.publication_status<>'待核' AND NEW.publication_status<>OLD.publication_status)
 EXECUTE FUNCTION glean_publication_changed();
ALTER TABLE screening_jobs ADD COLUMN text_failures integer NOT NULL DEFAULT 0;
ALTER TABLE paper_identifiers ADD COLUMN independently_seen boolean NOT NULL DEFAULT true;
UPDATE paper_identifiers i SET independently_seen=false WHERE EXISTS(
    SELECT FROM source_observations o WHERE o.paper_id=i.paper_id AND o.source='history');
ALTER TABLE source_observations ADD COLUMN observed_ids jsonb NOT NULL DEFAULT '{}';
UPDATE source_observations o SET observed_ids=jsonb_build_object(
    CASE o.source WHEN 'crossref' THEN 'doi' WHEN 'unpaywall' THEN 'doi' WHEN 'semanticscholar' THEN 's2'
      WHEN 'pubmed' THEN 'pmid' WHEN 'europepmc' THEN 'epmc' ELSE o.source END,o.source_key);
CREATE INDEX relation_targets ON paper_relations(target_type,target_value);
CREATE FUNCTION glean_ingest_refresh(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE old_data jsonb; old_conflict boolean;
BEGIN
    SELECT fields,has_field_conflict INTO old_data,old_conflict FROM papers WHERE id=pid;
    PERFORM glean_refresh_paper(pid);
    IF EXISTS(SELECT FROM papers WHERE id=pid AND (fields,has_field_conflict) IS DISTINCT FROM (old_data,old_conflict)) THEN
        UPDATE screening_jobs j SET stage='L1',status='queued',claim=NULL,available_at=now(),last_error='',text_failures=0
            FROM topic_memberships m WHERE j.paper_id=pid AND (m.topic_id,m.paper_id)=(j.topic_id,j.paper_id)
            AND NOT m.manual AND (j.stage<>'L1' OR j.status<>'queued');
    END IF;
END $$;

-- Bound Crossref's relevance-ranked bibliographic query budget independently for each mode.
-- ISSN harvesting is separate. Counters reserve attempts before a worker calls the upstream.
CREATE TABLE query_allowances(
    topic_id bigint NOT NULL REFERENCES topics,mode text NOT NULL, daily_pages integer NOT NULL CHECK(daily_pages>0),
    PRIMARY KEY(topic_id,mode)
);
INSERT INTO query_allowances VALUES(1,'backfill',200),(1,'incremental',100);
CREATE TABLE query_requests(topic_id bigint NOT NULL,mode text NOT NULL,day date NOT NULL,calls integer NOT NULL,
    PRIMARY KEY(topic_id,mode,day));

-- Persist each unknown value in the same indexed array as assessed values.
CREATE FUNCTION glean_complete_facets(tags text[], schema jsonb) RETURNS text[] LANGUAGE sql IMMUTABLE AS $$
 SELECT tags || ARRAY(SELECT (d->>'key')||':'||(d->>'pendingValue') FROM jsonb_array_elements(schema->'dimensions') d
    WHERE NOT EXISTS(SELECT FROM unnest(tags) x WHERE split_part(x,':',1)=d->>'key'))
$$;
CREATE FUNCTION glean_default_facets() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.facet_tags=glean_complete_facets(NEW.facet_tags,(SELECT facet_schema FROM topics WHERE id=NEW.topic_id));
    RETURN NEW;
END $$;
CREATE TRIGGER membership_defaults BEFORE INSERT OR UPDATE OF facet_tags ON topic_memberships FOR EACH ROW EXECUTE FUNCTION glean_default_facets();
UPDATE topic_memberships m SET facet_tags=glean_complete_facets(m.facet_tags,t.facet_schema) FROM topics t WHERE t.id=m.topic_id;
CREATE FUNCTION glean_changed_schema() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE topic_memberships SET facet_tags=glean_complete_facets(facet_tags,NEW.facet_schema) WHERE topic_id=NEW.id;
    RETURN NEW;
END $$;
CREATE TRIGGER topic_schema_defaults AFTER UPDATE OF facet_schema ON topics FOR EACH ROW WHEN (OLD.facet_schema<>NEW.facet_schema) EXECUTE FUNCTION glean_changed_schema();

-- Dated venue metrics from the verified llm-agent dictionary in 8ddb861.
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='AAAI';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='ACL';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='ASE';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='ICLR';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='KDD';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='NeurIPS';
UPDATE venues SET ccf='A',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='WWW';
UPDATE venues SET ccf='B',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='CIKM';
UPDATE venues SET ccf='B',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='EMNLP';
UPDATE venues SET ccf='C',metric_year=2026,metric_source='https://lib.ecnu.edu.cn/_upload/article/files/e2/d9/dd45764345088869915f6b3617a4/28891f1f-eb8a-4000-a279-6e7141d92488.pdf' WHERE name='ESWC';
UPDATE venues SET jif=11.6,metric_year=2025,metric_source='https://open.ieee.org/wp-content/uploads/IEEE-Title-List-September-2026.pdf' WHERE name='IEEE Transactions on Knowledge and Data Engineering';
UPDATE venues SET jif=4.2,metric_year=2025,metric_source='https://open.ieee.org/wp-content/uploads/IEEE-Title-List-September-2026.pdf' WHERE name='IEEE Access';
UPDATE venues SET jif=6.7,metric_year=2025,metric_source='https://niic.nsc.ru/component/phocadownload/category/7-publikatsii-sotrudnikov?download=4282:2025-if' WHERE name='Neurocomputing';
UPDATE venues SET jif=8.0,metric_year=2025,metric_source='https://niic.nsc.ru/component/phocadownload/category/7-publikatsii-sotrudnikov?download=4282:2025-if' WHERE name='Knowledge-Based Systems';
UPDATE venues SET jif=8.1,metric_year=2025,metric_source='https://niic.nsc.ru/component/phocadownload/category/7-publikatsii-sotrudnikov?download=4282:2025-if' WHERE name='Information Processing & Management';
UPDATE venues SET jif=9.0,metric_year=2025,metric_source='https://niic.nsc.ru/component/phocadownload/category/7-publikatsii-sotrudnikov?download=4282:2025-if' WHERE name='Engineering Applications of Artificial Intelligence';
UPDATE venues SET jif=9.4,metric_year=2025,metric_source='https://niic.nsc.ru/component/phocadownload/category/7-publikatsii-sotrudnikov?download=4282:2025-if' WHERE name='Expert Systems with Applications';
