package repository

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

var (
	ErrInventoryNotFound   = errors.New("inventory item not found")
	ErrDuplicateItemName   = errors.New("an item with that name already exists")
	ErrLoanNotFound        = errors.New("loan not found")
	ErrLoanAlreadyReturned = errors.New("this loan has already been returned")
	ErrInsufficientStock   = errors.New("not enough available units to lend")
	ErrQuantityBelowLoaned = errors.New("quantity cannot be less than the number currently on loan")
	ErrItemHasActiveLoans  = errors.New("return active loans for this item before deleting it")
)

// InventoryItem represents one catalog item and how many units are currently on loan.
type InventoryItem struct {
	ID        int64
	Name      string
	Category  string
	Quantity  *int // nil means uncounted / unspecified
	Loaned    int
	Location  string
	Notes     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Available returns the number of unloaned units, or nil when Quantity is uncounted.
func (i InventoryItem) Available() *int {
	if i.Quantity == nil {
		return nil
	}
	avail := max(0, *i.Quantity-i.Loaned)
	return &avail
}

// InventoryLoan represents one hardware loan managed by the inventory director or an admin.
type InventoryLoan struct {
	ID              int64
	ItemID          *int64
	ItemName        string
	Quantity        int
	BorrowerName    string
	BorrowerContact string
	Notes           string
	DueDate         string // optional YYYY-MM-DD
	LentByID        string
	LentByName      string
	LentAt          time.Time
	ReturnedByID    string
	ReturnedByName  string
	ReturnedAt      *time.Time
}

// InventoryManager is a Discord user or role granted inventory control in a guild.
type InventoryManager struct {
	GuildID     string
	SubjectType string // "user" or "role"
	SubjectID   string
	AddedBy     string
	CreatedAt   time.Time
}

type InventoryRepo struct{ DB *sql.DB }

func (r *InventoryRepo) write(fn func(ctx context.Context, q sqlRunner) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `PRAGMA busy_timeout=5000`); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	if err = fn(ctx, conn); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func scanInventoryItem(row bookingScanner) (*InventoryItem, error) {
	item := &InventoryItem{}
	var qty sql.NullInt64
	var created, updated int64
	err := row.Scan(&item.ID, &item.Name, &item.Category, &qty, &item.Location, &item.Notes, &created, &updated, &item.Loaned)
	if err != nil {
		return nil, err
	}
	if qty.Valid {
		v := int(qty.Int64)
		item.Quantity = &v
	}
	item.CreatedAt = time.Unix(created, 0)
	item.UpdatedAt = time.Unix(updated, 0)
	return item, nil
}

const inventoryItemSelect = `
SELECT i.id, i.name, i.category, i.quantity, i.location, i.notes, i.created_at, i.updated_at,
       COALESCE(l.loaned, 0) AS loaned
FROM inventory_items i
LEFT JOIN (
  SELECT item_id, SUM(quantity) AS loaned
  FROM inventory_loans
  WHERE returned_at IS NULL AND item_id IS NOT NULL
  GROUP BY item_id
) l ON l.item_id = i.id`

func (r *InventoryRepo) ListItems() ([]InventoryItem, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := r.DB.QueryContext(ctx, inventoryItemSelect+` ORDER BY i.name COLLATE NOCASE ASC, i.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryItem{}
	for rows.Next() {
		item, err := scanInventoryItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *item)
	}
	return out, rows.Err()
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

// NormalizeInventoryName returns the canonical Unicode-folded uniqueness key for an item name.
func NormalizeInventoryName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (r *InventoryRepo) CreateItem(item InventoryItem, now time.Time) (*InventoryItem, error) {
	var created *InventoryItem
	err := r.write(func(ctx context.Context, q sqlRunner) error {
		key := NormalizeInventoryName(item.Name)
		var exists int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(1) FROM inventory_items WHERE name_key = ?`, key).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return ErrDuplicateItemName
		}
		ts := now.Unix()
		res, err := q.ExecContext(ctx,
			`INSERT INTO inventory_items(name, name_key, category, quantity, location, notes, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			item.Name, key, item.Category, nullableInt(item.Quantity), item.Location, item.Notes, ts, ts)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		created, err = scanInventoryItem(q.QueryRowContext(ctx, inventoryItemSelect+` WHERE i.id = ?`, id))
		return err
	})
	return created, err
}

func (r *InventoryRepo) UpdateItem(item InventoryItem, now time.Time) (*InventoryItem, error) {
	var updated *InventoryItem
	err := r.write(func(ctx context.Context, q sqlRunner) error {
		existing, err := scanInventoryItem(q.QueryRowContext(ctx, inventoryItemSelect+` WHERE i.id = ?`, item.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInventoryNotFound
		}
		if err != nil {
			return err
		}
		key := NormalizeInventoryName(item.Name)
		var dup int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(1) FROM inventory_items WHERE name_key = ? AND id <> ?`, key, item.ID).Scan(&dup); err != nil {
			return err
		}
		if dup > 0 {
			return ErrDuplicateItemName
		}
		if item.Quantity != nil && *item.Quantity < existing.Loaned {
			return ErrQuantityBelowLoaned
		}
		if _, err := q.ExecContext(ctx,
			`UPDATE inventory_items SET name=?, name_key=?, category=?, quantity=?, location=?, notes=?, updated_at=? WHERE id=?`,
			item.Name, key, item.Category, nullableInt(item.Quantity), item.Location, item.Notes, now.Unix(), item.ID); err != nil {
			return err
		}
		updated, err = scanInventoryItem(q.QueryRowContext(ctx, inventoryItemSelect+` WHERE i.id = ?`, item.ID))
		return err
	})
	return updated, err
}

func (r *InventoryRepo) DeleteItem(id int64) error {
	return r.write(func(ctx context.Context, q sqlRunner) error {
		var loaned int
		err := q.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT SUM(quantity) FROM inventory_loans WHERE item_id = ? AND returned_at IS NULL), 0)
			 FROM inventory_items WHERE id = ?`, id, id).Scan(&loaned)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInventoryNotFound
		}
		if err != nil {
			return err
		}
		if loaned > 0 {
			return ErrItemHasActiveLoans
		}
		_, err = q.ExecContext(ctx, `DELETE FROM inventory_items WHERE id = ?`, id)
		return err
	})
}

// UpsertItems imports a batch of items in one transaction, matching existing
// rows by case-insensitive trimmed name.
func (r *InventoryRepo) UpsertItems(items []InventoryItem, now time.Time) (created, updated, skipped int, err error) {
	err = r.write(func(ctx context.Context, q sqlRunner) error {
		type existingRow struct {
			id     int64
			loaned int
		}
		byName := map[string]existingRow{}
		rows, err := q.QueryContext(ctx, inventoryItemSelect)
		if err != nil {
			return err
		}
		for rows.Next() {
			it, scanErr := scanInventoryItem(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			key := NormalizeInventoryName(it.Name)
			if _, ok := byName[key]; !ok {
				byName[key] = existingRow{id: it.ID, loaned: it.Loaned}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		ts := now.Unix()
		for _, item := range items {
			key := NormalizeInventoryName(item.Name)
			if ex, ok := byName[key]; ok {
				if item.Quantity != nil && *item.Quantity < ex.loaned {
					skipped++
					continue
				}
				if _, err := q.ExecContext(ctx,
					`UPDATE inventory_items SET name=?, name_key=?, category=?, quantity=?, location=?, notes=?, updated_at=? WHERE id=?`,
					item.Name, key, item.Category, nullableInt(item.Quantity), item.Location, item.Notes, ts, ex.id); err != nil {
					return err
				}
				updated++
				continue
			}
			res, err := q.ExecContext(ctx,
				`INSERT INTO inventory_items(name, name_key, category, quantity, location, notes, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
				item.Name, key, item.Category, nullableInt(item.Quantity), item.Location, item.Notes, ts, ts)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			byName[key] = existingRow{id: id, loaned: 0}
			created++
		}
		return nil
	})
	return created, updated, skipped, err
}

func scanInventoryLoan(row bookingScanner) (*InventoryLoan, error) {
	l := &InventoryLoan{}
	var itemID sql.NullInt64
	var lentAt int64
	var returnedAt sql.NullInt64
	err := row.Scan(
		&l.ID, &itemID, &l.ItemName, &l.Quantity,
		&l.BorrowerName, &l.BorrowerContact, &l.Notes, &l.DueDate,
		&l.LentByID, &l.LentByName, &lentAt,
		&l.ReturnedByID, &l.ReturnedByName, &returnedAt,
	)
	if err != nil {
		return nil, err
	}
	if itemID.Valid {
		v := itemID.Int64
		l.ItemID = &v
	}
	l.LentAt = time.Unix(lentAt, 0)
	if returnedAt.Valid {
		t := time.Unix(returnedAt.Int64, 0)
		l.ReturnedAt = &t
	}
	return l, nil
}

const inventoryLoanSelect = `
SELECT l.id, l.item_id, COALESCE(i.name, l.item_name) AS item_name, l.quantity,
       l.borrower_name, l.borrower_contact, l.notes, l.due_date,
       l.lent_by_id, l.lent_by_name, l.lent_at,
       l.returned_by_id, l.returned_by_name, l.returned_at
FROM inventory_loans l
LEFT JOIN inventory_items i ON i.id = l.item_id`

// ListLoans returns loans filtered by status ("active", "returned", or "" for all).
func (r *InventoryRepo) ListLoans(status string) ([]InventoryLoan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var query string
	switch status {
	case "active":
		query = inventoryLoanSelect + ` WHERE l.returned_at IS NULL ORDER BY CASE WHEN l.due_date = '' THEN 1 ELSE 0 END, l.due_date ASC, l.lent_at ASC, l.id ASC`
	case "returned":
		query = inventoryLoanSelect + ` WHERE l.returned_at IS NOT NULL ORDER BY l.returned_at DESC, l.id DESC`
	default:
		query = inventoryLoanSelect + ` ORDER BY CASE WHEN l.returned_at IS NULL THEN 0 ELSE 1 END, l.lent_at DESC, l.id DESC`
	}
	rows, err := r.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryLoan{}
	for rows.Next() {
		l, err := scanInventoryLoan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

func (r *InventoryRepo) LendItem(itemID int64, loan InventoryLoan, now time.Time) (*InventoryLoan, error) {
	var created *InventoryLoan
	err := r.write(func(ctx context.Context, q sqlRunner) error {
		item, err := scanInventoryItem(q.QueryRowContext(ctx, inventoryItemSelect+` WHERE i.id = ?`, itemID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInventoryNotFound
		}
		if err != nil {
			return err
		}
		if item.Quantity != nil && item.Loaned+loan.Quantity > *item.Quantity {
			return ErrInsufficientStock
		}
		res, err := q.ExecContext(ctx,
			`INSERT INTO inventory_loans(item_id, item_name, quantity, borrower_name, borrower_contact, notes, due_date, lent_by_id, lent_by_name, lent_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?)`,
			item.ID, item.Name, loan.Quantity, loan.BorrowerName, loan.BorrowerContact, loan.Notes, loan.DueDate,
			loan.LentByID, loan.LentByName, now.Unix())
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		created, err = scanInventoryLoan(q.QueryRowContext(ctx, inventoryLoanSelect+` WHERE l.id = ?`, id))
		return err
	})
	return created, err
}

func (r *InventoryRepo) ReturnLoan(loanID int64, actorID, actorName string, now time.Time) (*InventoryLoan, error) {
	var returned *InventoryLoan
	err := r.write(func(ctx context.Context, q sqlRunner) error {
		var returnedAt sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT returned_at FROM inventory_loans WHERE id = ?`, loanID).Scan(&returnedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLoanNotFound
		}
		if err != nil {
			return err
		}
		if returnedAt.Valid {
			return ErrLoanAlreadyReturned
		}
		if _, err := q.ExecContext(ctx,
			`UPDATE inventory_loans SET returned_by_id=?, returned_by_name=?, returned_at=? WHERE id=?`,
			actorID, actorName, now.Unix(), loanID); err != nil {
			return err
		}
		returned, err = scanInventoryLoan(q.QueryRowContext(ctx, inventoryLoanSelect+` WHERE l.id = ?`, loanID))
		return err
	})
	return returned, err
}

func (r *InventoryRepo) ListManagers(guildID string) ([]InventoryManager, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := r.DB.QueryContext(ctx,
		`SELECT guild_id, subject_type, subject_id, added_by, created_at
		 FROM inventory_managers WHERE guild_id = ?
		 ORDER BY subject_type ASC, created_at ASC, subject_id ASC`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryManager{}
	for rows.Next() {
		var m InventoryManager
		var created int64
		if err := rows.Scan(&m.GuildID, &m.SubjectType, &m.SubjectID, &m.AddedBy, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(created, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *InventoryRepo) AddManager(guildID, subjectType, subjectID, addedBy string, now time.Time) error {
	return r.write(func(ctx context.Context, q sqlRunner) error {
		_, err := q.ExecContext(ctx,
			`INSERT OR IGNORE INTO inventory_managers(guild_id, subject_type, subject_id, added_by, created_at) VALUES(?,?,?,?,?)`,
			guildID, subjectType, subjectID, addedBy, now.Unix())
		return err
	})
}

func (r *InventoryRepo) RemoveManager(guildID, subjectType, subjectID string) error {
	return r.write(func(ctx context.Context, q sqlRunner) error {
		_, err := q.ExecContext(ctx,
			`DELETE FROM inventory_managers WHERE guild_id = ? AND subject_type = ? AND subject_id = ?`,
			guildID, subjectType, subjectID)
		return err
	})
}

func (r *InventoryRepo) IsManager(guildID, userID string, roles []string) (bool, error) {
	managers, err := r.ListManagers(guildID)
	if err != nil {
		return false, err
	}
	for _, m := range managers {
		if m.SubjectType == "user" && m.SubjectID == userID {
			return true, nil
		}
		if m.SubjectType == "role" && slices.Contains(roles, m.SubjectID) {
			return true, nil
		}
	}
	return false, nil
}
