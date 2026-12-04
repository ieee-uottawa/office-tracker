package database

import "database/sql"

// migrateInventory adds the inventory, lending, and manager tables without
// touching existing attendance or booking data.
func migrateInventory(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS inventory_items (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 name_key TEXT NOT NULL UNIQUE,
 category TEXT NOT NULL DEFAULT '',
 quantity INTEGER CHECK (quantity IS NULL OR quantity >= 0),
 location TEXT NOT NULL DEFAULT '',
 notes TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_inventory_items_name ON inventory_items(name COLLATE NOCASE);

CREATE TABLE IF NOT EXISTS inventory_loans (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 item_id INTEGER REFERENCES inventory_items(id) ON DELETE SET NULL,
 item_name TEXT NOT NULL,
 quantity INTEGER NOT NULL CHECK (quantity > 0),
 borrower_name TEXT NOT NULL,
 borrower_contact TEXT NOT NULL DEFAULT '',
 notes TEXT NOT NULL DEFAULT '',
 due_date TEXT NOT NULL DEFAULT '',
 lent_by_id TEXT NOT NULL,
 lent_by_name TEXT NOT NULL,
 lent_at INTEGER NOT NULL,
 returned_by_id TEXT NOT NULL DEFAULT '',
 returned_by_name TEXT NOT NULL DEFAULT '',
 returned_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_inventory_loans_active ON inventory_loans(item_id) WHERE returned_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_inventory_loans_lent_at ON inventory_loans(lent_at DESC);

CREATE TABLE IF NOT EXISTS inventory_managers (
 guild_id TEXT NOT NULL,
 subject_type TEXT NOT NULL CHECK (subject_type IN ('user', 'role')),
 subject_id TEXT NOT NULL,
 added_by TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 PRIMARY KEY (guild_id, subject_type, subject_id)
);`)
	return err
}
