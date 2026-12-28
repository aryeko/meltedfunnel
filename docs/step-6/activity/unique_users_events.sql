SELECT toDate32(timestamp) - (toDayOfWeek(timestamp) - 1) AS week, uniqExact(if(link.person_id = '', events.distinct_id, link.person_id))
FROM events_v2 AS events
LEFT ANY JOIN (SELECT distinct_id, person_id FROM person_links FINAL WHERE project_id = {project:UInt64}) AS link
    ON link.distinct_id = events.distinct_id
WHERE project_id = {project:UInt64} AND toDate32(timestamp) >= {from:Date32} AND toDate32(timestamp) < {to:Date32}
GROUP BY week ORDER BY week
