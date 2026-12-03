-- Map each site once even when it supports multiple protocols for this model.
CREATE VIEW model_catalog AS
SELECT m.*, (m.enabled AND s.has_mapping) AS published, s.enabled_account_count, s.availability
FROM models m
CROSS JOIN LATERAL (
    SELECT count(pool_id) > 0 AS has_mapping, count(account_id) AS enabled_account_count,
           CASE WHEN count(account_id) = 0 THEN 'no_accounts'
                WHEN bool_or(state = 'available') THEN 'available'
                WHEN bool_or(state = 'unknown') THEN 'unknown'
                WHEN bool_or(state = 'at_capacity') THEN 'at_capacity'
                ELSE 'unhealthy' END AS availability
    FROM (
        SELECT site.pool_id, a.id AS account_id,
               CASE WHEN a.id IS NULL THEN NULL
                    WHEN ah.status = 'unavailable' OR ph.status = 'unavailable'
                         OR ah.cooldown_until > now() OR ph.cooldown_until > now() THEN 'unhealthy'
                    WHEN ah.current_concurrency >= a.max_concurrency THEN 'at_capacity'
                    WHEN ah.status IN ('healthy','degraded') AND ph.status IN ('healthy','degraded')
                         AND ah.current_concurrency IS NOT NULL THEN 'available'
                    ELSE 'unknown' END AS state
        FROM (SELECT DISTINCT p.id AS pool_id FROM mappings mp JOIN pools p ON p.id = mp.pool_id
              WHERE mp.model_id = m.id AND mp.enabled AND NOT mp.deleted AND p.enabled AND NOT p.deleted) site
        LEFT JOIN accounts a ON a.pool_id = site.pool_id AND a.enabled AND NOT a.deleted
        LEFT JOIN LATERAL (SELECT h.status,h.cooldown_until,h.current_concurrency FROM resource_health h
                           WHERE h.resource_type = 'account' AND h.resource_id = a.id
                             AND h.updated_at >= now() - interval '5 minutes'
                           ORDER BY h.updated_at DESC,h.instance_id LIMIT 1) ah ON true
        LEFT JOIN LATERAL (SELECT h.status,h.cooldown_until FROM resource_health h
                           WHERE h.resource_type = 'pool' AND h.resource_id = site.pool_id
                             AND h.updated_at >= now() - interval '5 minutes'
                           ORDER BY h.updated_at DESC,h.instance_id LIMIT 1) ph ON true
    ) candidates
) s;
