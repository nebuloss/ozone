-- Zones have a kind: "sites" zones name the sites (their names come from
-- the sites, never from records), "records" zones hold static records
-- (the internal DNS the operator writes). Every zone before this was a
-- sites zone.
ALTER TABLE zones ADD COLUMN kind TEXT NOT NULL DEFAULT 'sites' CHECK (kind IN ('sites', 'records'));
