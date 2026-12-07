-- What NPM did per site that ozone now does too: refuse common exploit
-- probes, cap the size of a request's body, redirect given paths, and
-- answer a websocket upstream's refusals with the site's own page.
ALTER TABLE sites ADD COLUMN block_exploits INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN max_body_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN redirects TEXT NOT NULL DEFAULT '[]';
ALTER TABLE sites ADD COLUMN websocket_fallback INTEGER NOT NULL DEFAULT 0;

