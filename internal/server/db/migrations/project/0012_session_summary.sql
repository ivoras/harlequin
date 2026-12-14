-- Context summaries: the model sees text in place of the session's messages
-- with id <= through_message_id. The messages themselves are kept; every
-- summary is kept too (the newest whose message still exists is in use, so a
-- rewind past it falls back to an older one).
CREATE TABLE session_summaries (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id         INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    through_message_id INTEGER NOT NULL,
    text               TEXT NOT NULL,
    model              TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_session_summaries_session ON session_summaries(session_id);
