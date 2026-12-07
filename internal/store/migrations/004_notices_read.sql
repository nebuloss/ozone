-- The notifications the operator has marked read, by id: kept while their
-- problem lasts, forgotten once it is gone, so the same problem starting
-- again is news.
CREATE TABLE notices_read (
    id      TEXT    PRIMARY KEY,
    read_at INTEGER NOT NULL
);
