SELECT first_week, week, count() FROM (
    SELECT minIf(toDate32(timestamp) - (toDayOfWeek(timestamp) - 1), event = 'signed_up') AS first_week,
        groupUniqArray(toDate32(timestamp) - (toDayOfWeek(timestamp) - 1)) AS weeks
    FROM events_v2 AS events
    LEFT ANY JOIN (SELECT distinct_id, person_id FROM person_links FINAL WHERE project_id = {project:UInt64}) AS link
    ON link.distinct_id = events.distinct_id
    WHERE project_id = {project:UInt64} AND toDate32(timestamp) < {to:Date32}
        AND (event = 'signed_up' OR toDate32(timestamp) >= toMonday({from:Date32}))
    GROUP BY if(link.person_id = '', events.distinct_id, link.person_id)
    HAVING countIf(event = 'signed_up') > 0 AND first_week >= toMonday({from:Date32})
) ARRAY JOIN weeks AS week
WHERE week >= first_week
GROUP BY first_week, week ORDER BY first_week, week
