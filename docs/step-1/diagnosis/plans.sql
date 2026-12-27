\set ON_ERROR_STOP 1
\pset pager off
\t on
PREPARE trend(bigint,text,timestamptz,timestamptz) AS SELECT date_trunc('day', timestamp, 'UTC') AS bucket, count(*) FROM events WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4 GROUP BY bucket ORDER BY bucket;
PREPARE users(bigint,timestamptz,timestamptz) AS SELECT date_trunc('week', timestamp, 'UTC') AS bucket, count(DISTINCT distinct_id) FROM events WHERE project_id = $1 AND timestamp >= $2 AND timestamp < $3 GROUP BY bucket ORDER BY bucket;
PREPARE breakdown(bigint,text,timestamptz,timestamptz,text,text,bigint) AS SELECT value, total FROM (SELECT coalesce(nullif(properties->>$5::text, ''), $6::text) AS value, count(*) AS total FROM events WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4 GROUP BY 1) counts ORDER BY total DESC, value COLLATE "C" LIMIT $7;
PREPARE tl(bigint,text,timestamptz,timestamptz,bigint) AS SELECT uuid, event, timestamp, properties FROM events WHERE project_id = $1 AND distinct_id = $2 AND timestamp > $3 AND timestamp < $4 ORDER BY timestamp DESC, uuid DESC LIMIT $5;
BEGIN;
DROP INDEX candidate_trend;
DROP INDEX candidate_unique_users_sorted;
DROP INDEX candidate_timeline;
SET LOCAL plan_cache_mode=force_custom_plan;
\echo '#### none | force_custom_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### none | force_custom_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### none | force_custom_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### none | force_custom_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
SET LOCAL plan_cache_mode=force_generic_plan;
\echo '#### none | force_generic_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### none | force_generic_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### none | force_generic_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### none | force_generic_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
ROLLBACK;
BEGIN;
DROP INDEX candidate_unique_users_sorted;
DROP INDEX candidate_timeline;
SET LOCAL plan_cache_mode=force_custom_plan;
\echo '#### trend | force_custom_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### trend | force_custom_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### trend | force_custom_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### trend | force_custom_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
SET LOCAL plan_cache_mode=force_generic_plan;
\echo '#### trend | force_generic_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### trend | force_generic_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### trend | force_generic_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### trend | force_generic_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
ROLLBACK;
BEGIN;
DROP INDEX candidate_trend;
DROP INDEX candidate_timeline;
SET LOCAL plan_cache_mode=force_custom_plan;
\echo '#### unique_users_sorted | force_custom_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### unique_users_sorted | force_custom_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### unique_users_sorted | force_custom_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### unique_users_sorted | force_custom_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
SET LOCAL plan_cache_mode=force_generic_plan;
\echo '#### unique_users_sorted | force_generic_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### unique_users_sorted | force_generic_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### unique_users_sorted | force_generic_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### unique_users_sorted | force_generic_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
ROLLBACK;
BEGIN;
DROP INDEX candidate_trend;
DROP INDEX candidate_unique_users_sorted;
SET LOCAL plan_cache_mode=force_custom_plan;
\echo '#### timeline | force_custom_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### timeline | force_custom_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### timeline | force_custom_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### timeline | force_custom_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
SET LOCAL plan_cache_mode=force_generic_plan;
\echo '#### timeline | force_generic_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### timeline | force_generic_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### timeline | force_generic_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### timeline | force_generic_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
ROLLBACK;
BEGIN;
SET LOCAL plan_cache_mode=force_custom_plan;
\echo '#### trend+unique_users_sorted+timeline | force_custom_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### trend+unique_users_sorted+timeline | force_custom_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### trend+unique_users_sorted+timeline | force_custom_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### trend+unique_users_sorted+timeline | force_custom_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
SET LOCAL plan_cache_mode=force_generic_plan;
\echo '#### trend+unique_users_sorted+timeline | force_generic_plan | trend'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE trend(1,'page_viewed','2026-06-30Z','2026-09-28Z');
\echo '#### trend+unique_users_sorted+timeline | force_generic_plan | users'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE users(1,'2026-06-30Z','2026-09-28Z');
\echo '#### trend+unique_users_sorted+timeline | force_generic_plan | breakdown'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE breakdown(1,'page_viewed','2026-06-30Z','2026-09-28Z','country','$$_posthog_breakdown_null_$$',11);
\echo '#### trend+unique_users_sorted+timeline | force_generic_plan | timeline'
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
EXPLAIN (ANALYZE,TIMING OFF) EXECUTE tl(1,'user_1','2026-06-30Z','2026-09-28Z',101);
ROLLBACK;
