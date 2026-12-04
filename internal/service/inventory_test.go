package service

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"office/internal/database"
	"office/internal/repository"

	"github.com/stretchr/testify/require"
)

func newInventoryTestService(t *testing.T) *InventoryService {
	t.Helper()
	db := database.Open(filepath.Join(t.TempDir(), "inv_svc.db"))
	t.Cleanup(func() { db.Close() })
	require.NoError(t, database.Migrate(db))
	return &InventoryService{Repo: &repository.InventoryRepo{DB: db}}
}

func TestInventoryImportAndExportCSV(t *testing.T) {
	svc := newInventoryTestService(t)
	now := time.Date(2026, 11, 20, 14, 0, 0, 0, time.UTC)

	// Covers real edge cases from Inventory - Sheet1.csv: UTF-8 BOM, blank rows,
	// empty name row, uncounted quantity, "1 pack", shifted location in quantity ("shelf 3").
	rawCSV := "\ufeffItem name,Type,Quantity,Notes,Location,To-do\r\n" +
		"STM32F303 Nucleo-32,Hardware,17,,3C and Locker 3 2nd shelf,\r\n" +
		"LED Lights Box,Hardware,,,3A,\r\n" +
		",,36,,3b,\r\n" +
		",,,,,\r\n" +
		"Paper Notes,Party-Box Stuff,1 pack,1 pack of many,Locker 1 - Event Items - Party Box,\r\n" +
		"staples,,1 pack,,locker 1 - last shelf,\r\n" +
		"Test Leads,,shelf 3 ,,,\r\n" +
		"Buttons,Miscellaneous,\"1,000\",,3B,\r\n" +
		"Bad Qty,Hardware,-4,,3A,\r\n" +
		"Decimal Qty,Hardware,1.5,,3A,\r\n" +
		"Bad Comma,Hardware,\"1,00\",,3A,\r\n" +
		"Sci Overflow,Hardware,1e999,,3A,\r\n" +
		"Overflow Qty,Hardware,999999999999999999999999,,3A,\r\n" +
		"Overflow Label,Hardware,999999999999999999999999 packs,,3A,\r\n"

	res, err := svc.ImportCSV(strings.NewReader(rawCSV), now)
	require.NoError(t, err)
	require.Equal(t, 6, res.Created)
	require.Equal(t, 0, res.Updated)
	require.Equal(t, 8, res.Skipped)

	items, err := svc.ListItems()
	require.NoError(t, err)
	byName := map[string]repository.InventoryItem{}
	for _, it := range items {
		byName[it.Name] = it
	}
	require.NotNil(t, byName["STM32F303 Nucleo-32"].Quantity)
	require.Equal(t, 17, *byName["STM32F303 Nucleo-32"].Quantity)
	require.Nil(t, byName["LED Lights Box"].Quantity)
	require.Equal(t, 1, *byName["Paper Notes"].Quantity)
	require.Equal(t, "1 pack of many", byName["Paper Notes"].Notes, "does not duplicate '1 pack' already in notes")
	require.Equal(t, 1, *byName["staples"].Quantity)
	require.Equal(t, "1 pack", byName["staples"].Notes)
	require.Nil(t, byName["Test Leads"].Quantity)
	require.Equal(t, "shelf 3", byName["Test Leads"].Location)
	require.NotNil(t, byName["Buttons"].Quantity)
	require.Equal(t, 1000, *byName["Buttons"].Quantity)

	// Re-importing the same CSV updates in place without creating duplicates.
	res2, err := svc.ImportCSV(strings.NewReader(rawCSV), now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, 0, res2.Created)
	require.Equal(t, 6, res2.Updated)
	require.Equal(t, 8, res2.Skipped)

	// Export and verify round-trip header and content.
	var exported bytes.Buffer
	require.NoError(t, svc.ExportCSV(&exported))
	require.Contains(t, exported.String(), "Item name,Type,Quantity,Notes,Location\n")
	require.Contains(t, exported.String(), "STM32F303 Nucleo-32,Hardware,17,,3C and Locker 3 2nd shelf\n")

	// Rejects CSV missing required stock columns so partial sheets cannot clear existing quantities.
	_, err = svc.ImportCSV(strings.NewReader("Item name,Location\nSTM32F303 Nucleo-32,3C\n"), now)
	require.Error(t, err)

	// Rejects CSV with rows missing required columns before writing.
	_, err = svc.ImportCSV(strings.NewReader("Item name,Type,Quantity,Notes,Location\nNew Item,Hardware\n"), now)
	require.Error(t, err)

	// Rejects duplicate item names within the same CSV before writing.
	_, err = svc.ImportCSV(strings.NewReader("Item name,Type,Quantity,Notes,Location\nDup,Hardware,1,,3A\ndup,Hardware,2,,3B\n"), now)
	require.Error(t, err)

	// Rejects duplicate mapped header aliases before writing.
	_, err = svc.ImportCSV(strings.NewReader("Item name,Type,Quantity,Qty,Notes,Location\nSTM32F303 Nucleo-32,Hardware,17,,,3C\n"), now)
	require.Error(t, err)

	// Rejects item names longer than 150 characters instead of truncating and colliding.
	longName := strings.Repeat("a", 151)
	_, err = svc.ImportCSV(strings.NewReader("Item name,Type,Quantity,Notes,Location\n"+longName+",Hardware,1,,3C\n"), now)
	require.Error(t, err)

	// Rejects overly long notes instead of silently truncating.
	longNotes := strings.Repeat("n", 501)
	_, err = svc.ImportCSV(strings.NewReader("Item name,Type,Quantity,Notes,Location\nNoteCheck,Hardware,1,"+longNotes+",3C\n"), now)
	require.Error(t, err)

	// Verify none of the rejected CSVs modified or inserted items.
	after, err := svc.ListItems()
	require.NoError(t, err)
	require.Len(t, after, 6)
	for _, it := range after {
		if it.Name == "STM32F303 Nucleo-32" {
			require.NotNil(t, it.Quantity)
			require.Equal(t, 17, *it.Quantity)
		}
	}
}

func TestInventoryValidationAndUncountedLoan(t *testing.T) {
	svc := newInventoryTestService(t)
	now := time.Now()

	_, err := svc.CreateItem(InventoryItemInput{Name: "   "}, now)
	require.Error(t, err)

	// Uncounted item can still be lent out.
	item, err := svc.CreateItem(InventoryItemInput{Name: "Heat gun", Category: "Technology", Location: "Shelf 2"}, now)
	require.NoError(t, err)
	require.Nil(t, item.Quantity)

	loan, err := svc.LendItem(InventoryLoanInput{
		ItemID:       item.ID,
		Quantity:     1,
		BorrowerName: "Alex",
		DueDate:      "2026-12-01",
	}, "100", "Mouad", now)
	require.NoError(t, err)
	require.Equal(t, "Alex", loan.BorrowerName)

	// Invalid due date is rejected.
	_, err = svc.LendItem(InventoryLoanInput{
		ItemID:       item.ID,
		Quantity:     1,
		BorrowerName: "Alex",
		DueDate:      "next-week",
	}, "100", "Mouad", now)
	require.Error(t, err)

	// Manager subject validation rejects non-digits.
	_, _, err = ValidateManagerSubject("user", "../evil")
	require.Error(t, err)
	_, _, err = ValidateManagerSubject("other", "12345")
	require.Error(t, err)
}
