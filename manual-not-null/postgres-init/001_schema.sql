CREATE TABLE manual_users (
    id INTEGER PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    active BOOLEAN NOT NULL,
    created_at TIMESTAMP NOT NULL
);

INSERT INTO manual_users (id, name, active, created_at)
VALUES (1, 'Initial', TRUE, '2026-01-01 00:00:00');
