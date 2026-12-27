-- Top browsers of page_viewed in the busiest project over all 90 days. Run six times, then
-- once with EXPLAIN (ANALYZE, BUFFERS). Usage:
--   docker exec -i meltedfunnel-postgres-1 psql -U meltedfunnel < docs/step-3/100m/browsers.sql
SELECT id FROM projects WHERE name = 'Benchmark 1' \gset
\timing on
SELECT value, total FROM (
    SELECT coalesce(nullif(properties->>'browser', ''), '$$_posthog_breakdown_null_$$') AS value, count(*) AS total
    FROM events
    WHERE project_id = :id AND event = 'page_viewed'
        AND timestamp >= '2026-06-30Z' AND timestamp < '2026-09-28Z'
    GROUP BY 1
) counts ORDER BY total DESC, value COLLATE "C" LIMIT 10;
