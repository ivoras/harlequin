-- Memory ids gained an "m" prefix (u.N -> mu.N) so they can't be mistaken for
-- document ids; rewrite the ids stored as text. Both sides get the same prefix,
-- so CHECK (memory_a < memory_b) still holds.
UPDATE memory_conflicts SET memory_a = 'm' || memory_a WHERE memory_a NOT LIKE 'm%';
UPDATE memory_conflicts SET memory_b = 'm' || memory_b WHERE memory_b NOT LIKE 'm%';
