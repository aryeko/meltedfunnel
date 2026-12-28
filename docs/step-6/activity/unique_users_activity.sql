-- Weeks at both ends of the range can count in part, so it looks at their days.
WITH bitShiftLeft(toUInt16(1), clamp(dateDiff('day', week, {from:Date32}), 0, 7)) AS first_day,
    bitShiftLeft(toUInt16(1), clamp(dateDiff('day', week, {to:Date32}), 0, 7)) AS end_day
SELECT week, uniqExact(if(link.person_id = '', events.distinct_id, link.person_id))
FROM activity AS events
LEFT ANY JOIN (SELECT distinct_id, person_id FROM person_links FINAL WHERE project_id = {project:UInt64}) AS link
    ON link.distinct_id = events.distinct_id
WHERE project_id = {project:UInt64} AND week > {from:Date32} - 7 AND week < {to:Date32}
    AND bitAnd(days, end_day - first_day) != 0
GROUP BY week ORDER BY week
