-- Aliases: other names of a site, each redirected to it. They replace the
-- short-name switch, which became the alias of the name's first label.
ALTER TABLE sites ADD COLUMN aliases TEXT NOT NULL DEFAULT '[]';
UPDATE sites SET aliases = json_array(substr(name, 1, instr(name, '.') - 1))
    WHERE short_name = 1 AND instr(name, '.') > 1;
ALTER TABLE sites DROP COLUMN short_name;
