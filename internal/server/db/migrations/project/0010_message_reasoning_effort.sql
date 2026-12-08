-- The reasoning effort a turn ran at, on its user message ('' = not recorded).
ALTER TABLE messages ADD COLUMN reasoning_effort TEXT NOT NULL DEFAULT '';
