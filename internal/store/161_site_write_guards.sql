-- Site-owned tables intentionally keep legacy/unassigned rows in a few cases,
-- so foreign keys cannot cover every site_id. These guards keep new writes from
-- recreating orphaned rows when a site is deleted during a background fetch.

CREATE TRIGGER IF NOT EXISTS site_probe_runs_site_guard
BEFORE INSERT ON site_probe_runs
WHEN NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'site_probe_runs requires an existing site');
END;

CREATE TRIGGER IF NOT EXISTS site_probe_samples_parent_guard
BEFORE INSERT ON site_probe_samples
WHEN NOT EXISTS (
  SELECT 1 FROM site_probe_runs r
  JOIN sites s ON s.id = r.site_id
  WHERE r.id = NEW.run_id AND r.site_id = NEW.site_id
)
BEGIN
  SELECT RAISE(ABORT, 'site_probe_samples requires a matching live run');
END;

CREATE TRIGGER IF NOT EXISTS site_probe_heartbeats_site_guard
BEFORE INSERT ON site_probe_heartbeats
WHEN NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'site_probe_heartbeats requires an existing site');
END;

CREATE TRIGGER IF NOT EXISTS site_probe_external_site_guard
BEFORE INSERT ON site_probe_external
WHEN NEW.site_id != 0 AND NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'site_probe_external requires an existing site or site_id 0');
END;

CREATE TRIGGER IF NOT EXISTS site_probe_external_history_site_guard
BEFORE INSERT ON site_probe_external_history
WHEN NEW.site_id != 0 AND NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'site_probe_external_history requires an existing site or site_id 0');
END;

CREATE TRIGGER IF NOT EXISTS site_announcements_site_guard
BEFORE INSERT ON site_announcements
WHEN NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'site_announcements requires an existing site');
END;

CREATE TRIGGER IF NOT EXISTS price_quotes_site_guard
BEFORE INSERT ON price_quotes
WHEN NEW.site_id != 0 AND NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'price_quotes requires an existing site or site_id 0');
END;

CREATE TRIGGER IF NOT EXISTS keepalive_events_site_guard
BEFORE INSERT ON keepalive_events
WHEN NEW.site_id != 0 AND NOT EXISTS (SELECT 1 FROM sites WHERE id = NEW.site_id)
BEGIN
  SELECT RAISE(ABORT, 'keepalive_events requires an existing site or site_id 0');
END;
