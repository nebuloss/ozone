-- Static records leave the zones: they are answered by their exact name,
-- wherever it is, and grouped under a name only to organise them (as a
-- DNS server has a name). Zones are the sites' again, so they lose their
-- kind.
CREATE TABLE record_groups (
    id   INTEGER PRIMARY KEY,
    name TEXT    NOT NULL UNIQUE
);

-- Each record's group: the most specific records zone holding it, else
-- (a record no zone held) its parent domain, the name without its first
-- label ("*" for a wildcard), or the name itself (without "*.") when that
-- would leave a single label.
CREATE TEMP TABLE record_home (id INTEGER PRIMARY KEY, grp TEXT NOT NULL);
INSERT INTO record_home (id, grp)
WITH bare AS (
    SELECT id, name,
           CASE WHEN name LIKE '*.%' THEN substr(name, 3) ELSE name END AS b,
           substr(name, instr(name, '.') + 1) AS parent
      FROM dns_records
)
SELECT id, COALESCE(
    (SELECT z.suffix FROM zones z
      WHERE z.kind = 'records' AND (b = z.suffix OR substr(b, -length(z.suffix) - 1) = '.' || z.suffix)
      ORDER BY length(z.suffix) DESC LIMIT 1),
    CASE WHEN instr(name, '.') > 0 AND instr(parent, '.') > 0 THEN parent ELSE b END)
FROM bare;

-- Every records zone becomes a group, with or without records.
INSERT OR IGNORE INTO record_groups (name) SELECT suffix FROM zones WHERE kind = 'records' ORDER BY suffix;
INSERT OR IGNORE INTO record_groups (name) SELECT DISTINCT grp FROM record_home ORDER BY grp;

CREATE TABLE dns_records_new (
    id       INTEGER PRIMARY KEY,
    group_id INTEGER NOT NULL REFERENCES record_groups (id) ON DELETE CASCADE,
    name     TEXT    NOT NULL,
    type     TEXT    NOT NULL CHECK (type IN ('A', 'AAAA', 'CNAME')),
    value    TEXT    NOT NULL,
    UNIQUE (name, type, value)
);
INSERT INTO dns_records_new (id, group_id, name, type, value)
SELECT r.id, g.id, r.name, r.type, r.value
  FROM dns_records r
  JOIN temp.record_home h ON h.id = r.id
  JOIN record_groups g ON g.name = h.grp;
DROP TABLE dns_records;
ALTER TABLE dns_records_new RENAME TO dns_records;
CREATE INDEX dns_records_group ON dns_records (group_id);
DROP TABLE temp.record_home;

-- Zones: the sites zones, without a kind.
CREATE TABLE zones_new (
    suffix TEXT PRIMARY KEY,
    mode   TEXT NOT NULL CHECK (mode IN ('authoritative', 'explicit', 'none'))
);
INSERT INTO zones_new (suffix, mode) SELECT suffix, mode FROM zones WHERE kind = 'sites';
DROP TABLE zones;
ALTER TABLE zones_new RENAME TO zones;
