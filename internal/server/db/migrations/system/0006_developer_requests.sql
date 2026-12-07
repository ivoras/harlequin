-- Requests the agent files for the harness developers (developer_request tool):
-- missing tools, permissions or features, collected for future work.
CREATE TABLE IF NOT EXISTS developer_requests (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL,
    request    TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
