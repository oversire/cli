-- The schema of events.db as the daemon before the move made it. usage gets the column tie later.
CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL, seen_at INTEGER NOT NULL, kind TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT,
	repo TEXT, machine TEXT, provider TEXT, session TEXT, corr TEXT, actor_type TEXT NOT NULL, actor TEXT NOT NULL,
	on_behalf TEXT, via TEXT NOT NULL, summary TEXT NOT NULL, payload TEXT, private INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS events_item ON events(item, at);
CREATE INDEX IF NOT EXISTS events_parent ON events(parent_item, at);
CREATE INDEX IF NOT EXISTS events_session ON events(session, at);
CREATE INDEX IF NOT EXISTS events_kind ON events(kind, at);
CREATE INDEX IF NOT EXISTS events_actor ON events(actor, at);
CREATE TABLE IF NOT EXISTS item_links (item TEXT PRIMARY KEY, parent TEXT, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS item_links_parent ON item_links(parent);
CREATE TABLE IF NOT EXISTS outbox (seq INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS hints (seq INTEGER PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS usage (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at INTEGER NOT NULL,
	seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, runtime TEXT, model TEXT NOT NULL, account TEXT,
	observed_account TEXT, agent TEXT, session TEXT NOT NULL, subagent TEXT, subagent_type TEXT, subagent_task TEXT, role TEXT,
	phase TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT, repo TEXT, input INTEGER NOT NULL, output INTEGER NOT NULL,
	cache_read INTEGER NOT NULL, cache_write_5m INTEGER NOT NULL, cache_write_1h INTEGER NOT NULL, reasoning INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS usage_at ON usage(at);
CREATE INDEX IF NOT EXISTS usage_item ON usage(item, at);
CREATE INDEX IF NOT EXISTS usage_parent ON usage(parent_item, at);
CREATE INDEX IF NOT EXISTS usage_session ON usage(session, at);
CREATE TABLE IF NOT EXISTS usage_outbox (seq INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS spans (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, start_ms INTEGER NOT NULL,
	end_ms INTEGER NOT NULL, seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, session TEXT NOT NULL,
	subagent TEXT, subagent_type TEXT, model TEXT, kind TEXT NOT NULL, sub TEXT, name TEXT, host TEXT,
	approx INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL, turn INTEGER, parent TEXT, waits_on TEXT, output_tokens INTEGER,
	phase TEXT, runtime TEXT, agent TEXT, item TEXT, parent_item TEXT, project TEXT, repo TEXT, tie TEXT);
CREATE INDEX IF NOT EXISTS spans_item ON spans(item, start_ms);
CREATE INDEX IF NOT EXISTS spans_parent ON spans(parent_item, start_ms);
CREATE INDEX IF NOT EXISTS spans_session ON spans(session, subagent, start_ms);
CREATE TABLE IF NOT EXISTS spans_outbox (seq INTEGER PRIMARY KEY);
