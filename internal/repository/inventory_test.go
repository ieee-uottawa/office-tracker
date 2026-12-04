package repository

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"office/internal/database"

	"github.com/stretchr/testify/require"
)

func newInventoryTestRepo(t *testing.T) *InventoryRepo {
	t.Helper()
	db := database.Open(filepath.Join(t.TempDir(), "inventory.db"))
	t.Cleanup(func() { db.Close() })
	require.NoError(t, database.Migrate(db))
	return &InventoryRepo{DB: db}
}

func intPtr(n int) *int { return &n }

func TestInventoryCRUDAndLoanLifecycle(t *testing.T) {
	repo := newInventoryTestRepo(t)
	now := time.Date(2026, 11, 20, 14, 0, 0, 0, time.UTC)

	created, err := repo.CreateItem(InventoryItem{
		Name:     "Raspberry Pi 5",
		Category: "Hardware",
		Quantity: intPtr(3),
		Location: "3e - Locker 3",
		Notes:    "With bumpers",
	}, now)
	require.NoError(t, err)
	require.Equal(t, 3, *created.Quantity)
	require.Equal(t, 0, created.Loaned)
	require.Equal(t, 3, *created.Available())

	// Duplicate names (case-insensitive, including Unicode) are rejected on create and update.
	_, err = repo.CreateItem(InventoryItem{Name: "raspberry pi 5", Quantity: intPtr(1)}, now)
	require.ErrorIs(t, err, ErrDuplicateItemName)
	_, err = repo.CreateItem(InventoryItem{Name: "Équerre", Quantity: intPtr(1)}, now)
	require.NoError(t, err)
	_, err = repo.CreateItem(InventoryItem{Name: "équerre", Quantity: intPtr(1)}, now)
	require.ErrorIs(t, err, ErrDuplicateItemName)
	other, err := repo.CreateItem(InventoryItem{Name: "Multimeter", Quantity: intPtr(2)}, now)
	require.NoError(t, err)
	_, err = repo.UpdateItem(InventoryItem{ID: other.ID, Name: "RASPBERRY PI 5", Quantity: intPtr(2)}, now)
	require.ErrorIs(t, err, ErrDuplicateItemName)

	// Lend 2 of 3 units.
	loan1, err := repo.LendItem(created.ID, InventoryLoan{
		Quantity:        2,
		BorrowerName:    "Quinn",
		BorrowerContact: "@quinn",
		DueDate:         "2026-11-27",
		LentByID:        "100000001",
		LentByName:      "Mouad",
	}, now)
	require.NoError(t, err)
	require.Equal(t, "Raspberry Pi 5", loan1.ItemName)

	// Trying to lend 2 more fails because only 1 is left.
	_, err = repo.LendItem(created.ID, InventoryLoan{
		Quantity:     2,
		BorrowerName: "Sam",
		LentByID:     "100000001",
		LentByName:   "Mouad",
	}, now)
	require.ErrorIs(t, err, ErrInsufficientStock)

	// Lowering quantity below active loaned count (2) is rejected.
	_, err = repo.UpdateItem(InventoryItem{ID: created.ID, Name: "Raspberry Pi 5", Quantity: intPtr(1)}, now)
	require.ErrorIs(t, err, ErrQuantityBelowLoaned)

	// Deleting an item with active loans is rejected.
	require.ErrorIs(t, repo.DeleteItem(created.ID), ErrItemHasActiveLoans)

	// Return the loan, then delete the item; returned loan history retains item name.
	returned, err := repo.ReturnLoan(loan1.ID, "100000001", "Mouad", now.Add(time.Hour))
	require.NoError(t, err)
	require.NotNil(t, returned.ReturnedAt)
	_, err = repo.ReturnLoan(loan1.ID, "100000001", "Mouad", now.Add(2*time.Hour))
	require.ErrorIs(t, err, ErrLoanAlreadyReturned)

	require.NoError(t, repo.DeleteItem(created.ID))
	history, err := repo.ListLoans("returned")
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Nil(t, history[0].ItemID)
	require.Equal(t, "Raspberry Pi 5", history[0].ItemName)
}

func TestInventoryConcurrentLendNeverOversubscribes(t *testing.T) {
	repo := newInventoryTestRepo(t)
	now := time.Now()
	item, err := repo.CreateItem(InventoryItem{Name: "Logic Analyzer", Quantity: intPtr(1)}, now)
	require.NoError(t, err)

	var wg sync.WaitGroup
	results := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, lendErr := repo.LendItem(item.ID, InventoryLoan{
				Quantity:     1,
				BorrowerName: "Borrower",
				LentByID:     "100",
				LentByName:   "Mouad",
			}, now)
			results <- lendErr
		}()
	}
	wg.Wait()
	close(results)

	succeeded, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case err == ErrInsufficientStock:
			conflicts++
		default:
			require.NoError(t, err)
		}
	}
	require.Equal(t, 1, succeeded)
	require.Equal(t, 5, conflicts)
}

func TestInventoryManagers(t *testing.T) {
	repo := newInventoryTestRepo(t)
	now := time.Now()

	ok, err := repo.IsManager("exec", "100000001", []string{"exec"})
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, repo.AddManager("exec", "user", "100000001", "admin", now))
	require.NoError(t, repo.AddManager("exec", "role", "999000111", "admin", now))

	ok, err = repo.IsManager("exec", "100000001", []string{"exec"})
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = repo.IsManager("exec", "200000002", []string{"exec", "999000111"})
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, repo.RemoveManager("exec", "user", "100000001"))
	ok, err = repo.IsManager("exec", "100000001", []string{"exec"})
	require.NoError(t, err)
	require.False(t, ok)
}
