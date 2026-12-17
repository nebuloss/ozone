-- A site's health checks: requests it must keep answering. A change that makes
-- one fail, when it passed before, is undone.
ALTER TABLE sites ADD COLUMN health_checks TEXT NOT NULL DEFAULT '[]';
