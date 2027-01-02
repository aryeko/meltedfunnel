SELECT first_week, week, count() FROM (
    SELECT minIf(events.week, has(names, 'signed_up')) AS first_week, groupUniqArray(events.week) AS weeks
    FROM activity AS events
    LEFT ANY JOIN (SELECT distinct_id, person_id FROM person_links FINAL WHERE project_id = {project:UInt64}) AS link
    ON link.distinct_id = events.distinct_id
    WHERE project_id = {project:UInt64} AND events.week < {to:Date32}
        AND (has(names, 'signed_up') OR events.week >= toMonday({from:Date32}))
    GROUP BY if(link.person_id = '', events.distinct_id, link.person_id)
    HAVING countIf(has(names, 'signed_up')) > 0 AND first_week >= toMonday({from:Date32})
) ARRAY JOIN weeks AS week
WHERE week >= first_week
GROUP BY first_week, week ORDER BY first_week, week
