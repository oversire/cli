-- Times are Unix milliseconds, and 0 means not set. Days are YYYY-MM-DD.
CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT NOT NULL, user INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX people_user ON people(user) WHERE user = 1;

CREATE TABLE projects (id TEXT PRIMARY KEY, account TEXT NOT NULL, key TEXT NOT NULL, old_keys TEXT NOT NULL DEFAULT '[]',
	name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', next_number INTEGER NOT NULL DEFAULT 1,
	lead TEXT NOT NULL DEFAULT '', default_assignee TEXT NOT NULL DEFAULT '', logo TEXT NOT NULL DEFAULT '',
	features TEXT NOT NULL DEFAULT '{}', change_seq INTEGER NOT NULL DEFAULT 0, archived_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE (account, key));
CREATE TABLE statuses (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, name TEXT NOT NULL, color TEXT NOT NULL DEFAULT '',
	grp TEXT NOT NULL, sort INTEGER NOT NULL);
CREATE INDEX statuses_project ON statuses(project_id, sort);
CREATE TABLE labels (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, name TEXT NOT NULL, color TEXT NOT NULL DEFAULT '');
CREATE INDEX labels_project ON labels(project_id);

-- row is explicit, so VACUUM keeps the rowid that item_text uses. A linked item has no number.
CREATE TABLE items (row INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, project_id TEXT NOT NULL, number INTEGER,
	title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '', status_id TEXT NOT NULL DEFAULT '', priority TEXT NOT NULL DEFAULT '',
	estimate TEXT NOT NULL DEFAULT '', start_day TEXT NOT NULL DEFAULT '', due_day TEXT NOT NULL DEFAULT '',
	parent_id TEXT NOT NULL DEFAULT '', triage TEXT NOT NULL DEFAULT '', snoozed_until INTEGER NOT NULL DEFAULT 0,
	duplicate_of TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL DEFAULT 1, text_revision INTEGER NOT NULL DEFAULT 1,
	text_by TEXT NOT NULL DEFAULT '', text_at INTEGER NOT NULL DEFAULT 0, author TEXT NOT NULL DEFAULT '',
	author_agent TEXT NOT NULL DEFAULT '', updated_by TEXT NOT NULL DEFAULT '', updated_agent TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, activity_at INTEGER NOT NULL,
	archived_at INTEGER NOT NULL DEFAULT 0, deleted_at INTEGER NOT NULL DEFAULT 0, UNIQUE (project_id, number));
CREATE INDEX items_activity ON items(project_id, activity_at DESC);
CREATE INDEX items_parent ON items(parent_id) WHERE parent_id != '';
CREATE TABLE item_labels (item_id TEXT NOT NULL, label_id TEXT NOT NULL, PRIMARY KEY (item_id, label_id)) WITHOUT ROWID;
CREATE TABLE item_people (item_id TEXT NOT NULL, person_id TEXT NOT NULL, PRIMARY KEY (item_id, person_id)) WITHOUT ROWID;

CREATE TABLE comments (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, body TEXT NOT NULL, author TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, edited_at INTEGER NOT NULL DEFAULT 0,
	deleted_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX comments_item ON comments(item_id, created_at);

-- other_id is a built-in item, the other_* columns are a linked item. One pair has one row.
CREATE TABLE relations (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, kind TEXT NOT NULL, other_id TEXT NOT NULL DEFAULT '',
	other_account TEXT NOT NULL DEFAULT '', other_project TEXT NOT NULL DEFAULT '', other_item TEXT NOT NULL DEFAULT '',
	other_key TEXT NOT NULL DEFAULT '', other_url TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX relations_built ON relations(item_id, kind, other_id) WHERE other_id != '';
CREATE UNIQUE INDEX relations_linked ON relations(item_id, kind, other_account, other_item) WHERE other_id = '';
CREATE INDEX relations_item ON relations(item_id);
CREATE INDEX relations_other ON relations(other_id);

CREATE TABLE links (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, url TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
	UNIQUE (item_id, url));

CREATE TABLE epics (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, title TEXT NOT NULL, goal TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL, lead TEXT NOT NULL DEFAULT '', start_day TEXT NOT NULL DEFAULT '', target_day TEXT NOT NULL DEFAULT '',
	health TEXT NOT NULL DEFAULT '', event_key TEXT NOT NULL, sort INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, archived_at INTEGER NOT NULL DEFAULT 0, deleted_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX epics_project ON epics(project_id);
CREATE TABLE epic_updates (id TEXT PRIMARY KEY, epic_id TEXT NOT NULL, health TEXT NOT NULL DEFAULT '', body TEXT NOT NULL,
	author TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
-- One item has at most one epic.
CREATE TABLE epic_items (item_id TEXT PRIMARY KEY, epic_id TEXT NOT NULL, linked_at INTEGER NOT NULL);
CREATE INDEX epic_items_epic ON epic_items(epic_id);

-- inline marks a picture of a body or a comment.
CREATE TABLE files (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, name TEXT NOT NULL, mime TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL, sha256 TEXT NOT NULL, inline INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX files_item ON files(item_id);

-- The old address of a moved object, and its history from before the move. old_activity makes no event.
CREATE TABLE origins (kind TEXT NOT NULL, vendor TEXT NOT NULL, account TEXT NOT NULL, old_id TEXT NOT NULL,
	old_key TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '', item_id TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (kind, vendor, account, old_id));
CREATE INDEX origins_old_id ON origins(old_id);
CREATE INDEX origins_old_key ON origins(old_key);
CREATE INDEX origins_url ON origins(url);
CREATE TABLE old_activity (item_id TEXT NOT NULL, at INTEGER NOT NULL, actor TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '');
CREATE INDEX old_activity_item ON old_activity(item_id, at);
-- The old and new values of an event row, which its payload does not hold.
CREATE TABLE item_changes (event_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, changes TEXT NOT NULL);
CREATE INDEX item_changes_item ON item_changes(item_id);

CREATE VIRTUAL TABLE item_text USING fts5(key, title, body, comments);
CREATE TRIGGER item_text_insert AFTER INSERT ON items BEGIN
	INSERT INTO item_text (rowid, key, title, body, comments) VALUES (new.row,
		COALESCE((SELECT key FROM projects WHERE id = new.project_id) || '-' || new.number, ''), new.title, new.body, '');
END;
CREATE TRIGGER item_text_update AFTER UPDATE OF title, body, number, project_id ON items BEGIN
	UPDATE item_text SET key = COALESCE((SELECT key FROM projects WHERE id = new.project_id) || '-' || new.number, ''),
		title = new.title, body = new.body WHERE rowid = new.row;
END;
CREATE TRIGGER item_text_delete AFTER DELETE ON items BEGIN
	DELETE FROM item_text WHERE rowid = old.row;
END;
CREATE TRIGGER comment_text_insert AFTER INSERT ON comments BEGIN
	UPDATE item_text SET comments = COALESCE((SELECT group_concat(body, char(10)) FROM comments
		WHERE item_id = new.item_id AND deleted_at = 0), '') WHERE rowid = (SELECT row FROM items WHERE id = new.item_id);
END;
CREATE TRIGGER comment_text_update AFTER UPDATE OF body, deleted_at ON comments BEGIN
	UPDATE item_text SET comments = COALESCE((SELECT group_concat(body, char(10)) FROM comments
		WHERE item_id = new.item_id AND deleted_at = 0), '') WHERE rowid = (SELECT row FROM items WHERE id = new.item_id);
END;
