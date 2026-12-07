-- DNS queries a second each client may send, with a burst of twice
-- that; 0 is no limit. A forwarding agent asks for a whole zone, so it is
-- settable.
ALTER TABLE settings ADD COLUMN dns_rate_limit INTEGER NOT NULL DEFAULT 200;
