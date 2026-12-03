UPDATE members
SET name = CASE WHEN role = 'admin' THEN 'Administrator' ELSE left(split_part(email, '@', 1), 120) END
WHERE btrim(name) = '' OR lower(btrim(name)) = lower(email);
