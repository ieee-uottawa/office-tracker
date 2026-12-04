package service

import (
	"encoding/csv"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"office/internal/repository"
)

const (
	InventorySubjectUser = "user"
	InventorySubjectRole = "role"
)

var (
	ErrInventoryPermission = errors.New("only the McNaughton Centre Director or an admin can manage inventory")
)

type InventoryInputError string

func (e InventoryInputError) Error() string { return string(e) }

func InventoryErrorMessage(err error) string {
	var input InventoryInputError
	if errors.As(err, &input) {
		return capitalize(input.Error())
	}
	for _, known := range []error{
		ErrInventoryPermission,
		repository.ErrInventoryNotFound,
		repository.ErrDuplicateItemName,
		repository.ErrLoanNotFound,
		repository.ErrLoanAlreadyReturned,
		repository.ErrInsufficientStock,
		repository.ErrQuantityBelowLoaned,
		repository.ErrItemHasActiveLoans,
	} {
		if errors.Is(err, known) {
			return capitalize(known.Error()) + "."
		}
	}
	return "Couldn't save the change. Please try again."
}

type InventoryItemInput struct {
	Name     string
	Category string
	Quantity *int
	Location string
	Notes    string
}

type InventoryLoanInput struct {
	ItemID          int64
	Quantity        int
	BorrowerName    string
	BorrowerContact string
	DueDate         string
	Notes           string
}

type InventoryImportResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
}

type InventoryService struct {
	Repo *repository.InventoryRepo
}

func cleanInventoryText(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
}

func validateItemInput(in InventoryItemInput) (repository.InventoryItem, error) {
	name := cleanInventoryText(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 150 {
		return repository.InventoryItem{}, InventoryInputError("enter an item name between 1 and 150 characters")
	}
	category := cleanInventoryText(in.Category)
	if utf8.RuneCountInString(category) > 80 {
		return repository.InventoryItem{}, InventoryInputError("category must be 80 characters or fewer")
	}
	location := cleanInventoryText(in.Location)
	if utf8.RuneCountInString(location) > 200 {
		return repository.InventoryItem{}, InventoryInputError("location must be 200 characters or fewer")
	}
	notes := cleanInventoryText(in.Notes)
	if utf8.RuneCountInString(notes) > 500 {
		return repository.InventoryItem{}, InventoryInputError("notes must be 500 characters or fewer")
	}
	var qty *int
	if in.Quantity != nil {
		if *in.Quantity < 0 || *in.Quantity > 1000000 {
			return repository.InventoryItem{}, InventoryInputError("quantity must be between 0 and 1,000,000")
		}
		v := *in.Quantity
		qty = &v
	}
	return repository.InventoryItem{
		Name:     name,
		Category: category,
		Quantity: qty,
		Location: location,
		Notes:    notes,
	}, nil
}

func (s *InventoryService) CanManage(guildID, userID string, roles []string, isAdmin bool) (bool, error) {
	if isAdmin {
		return true, nil
	}
	if guildID == "" || userID == "" {
		return false, nil
	}
	return s.Repo.IsManager(guildID, userID, roles)
}

func (s *InventoryService) ListItems() ([]repository.InventoryItem, error) {
	return s.Repo.ListItems()
}

func (s *InventoryService) CreateItem(in InventoryItemInput, now time.Time) (*repository.InventoryItem, error) {
	item, err := validateItemInput(in)
	if err != nil {
		return nil, err
	}
	return s.Repo.CreateItem(item, now)
}

func (s *InventoryService) UpdateItem(id int64, in InventoryItemInput, now time.Time) (*repository.InventoryItem, error) {
	if id <= 0 {
		return nil, repository.ErrInventoryNotFound
	}
	item, err := validateItemInput(in)
	if err != nil {
		return nil, err
	}
	item.ID = id
	return s.Repo.UpdateItem(item, now)
}

func (s *InventoryService) DeleteItem(id int64) error {
	if id <= 0 {
		return repository.ErrInventoryNotFound
	}
	return s.Repo.DeleteItem(id)
}

func (s *InventoryService) ListLoans(status string) ([]repository.InventoryLoan, error) {
	switch status {
	case "", "active", "returned":
		return s.Repo.ListLoans(status)
	default:
		return nil, InventoryInputError("invalid loan filter")
	}
}

func (s *InventoryService) LendItem(in InventoryLoanInput, actorID, actorName string, now time.Time) (*repository.InventoryLoan, error) {
	if in.ItemID <= 0 {
		return nil, InventoryInputError("choose an item to lend")
	}
	if in.Quantity < 1 || in.Quantity > 1000000 {
		return nil, InventoryInputError("quantity must be at least 1")
	}
	borrower := cleanInventoryText(in.BorrowerName)
	if borrower == "" || utf8.RuneCountInString(borrower) > 120 {
		return nil, InventoryInputError("enter the borrower's name")
	}
	contact := cleanInventoryText(in.BorrowerContact)
	if utf8.RuneCountInString(contact) > 120 {
		return nil, InventoryInputError("contact must be 120 characters or fewer")
	}
	notes := cleanInventoryText(in.Notes)
	if utf8.RuneCountInString(notes) > 500 {
		return nil, InventoryInputError("notes must be 500 characters or fewer")
	}
	dueDate := strings.TrimSpace(in.DueDate)
	if dueDate != "" {
		if _, err := time.Parse("2006-01-02", dueDate); err != nil {
			return nil, InventoryInputError("due date must be YYYY-MM-DD")
		}
	}
	actorName = cleanInventoryText(actorName)
	if actorName == "" {
		actorName = actorID
	}
	return s.Repo.LendItem(in.ItemID, repository.InventoryLoan{
		Quantity:        in.Quantity,
		BorrowerName:    borrower,
		BorrowerContact: contact,
		Notes:           notes,
		DueDate:         dueDate,
		LentByID:        actorID,
		LentByName:      actorName,
	}, now)
}

func (s *InventoryService) ReturnLoan(loanID int64, actorID, actorName string, now time.Time) (*repository.InventoryLoan, error) {
	if loanID <= 0 {
		return nil, repository.ErrLoanNotFound
	}
	actorName = cleanInventoryText(actorName)
	if actorName == "" {
		actorName = actorID
	}
	return s.Repo.ReturnLoan(loanID, actorID, actorName, now)
}

func (s *InventoryService) ListManagers(guildID string) ([]repository.InventoryManager, error) {
	return s.Repo.ListManagers(guildID)
}

// ValidateManagerSubject normalizes and validates a manager subject type and Discord snowflake ID.
func ValidateManagerSubject(subjectType, subjectID string) (string, string, error) {
	subjectType = strings.ToLower(strings.TrimSpace(subjectType))
	if subjectType != InventorySubjectUser && subjectType != InventorySubjectRole {
		return "", "", InventoryInputError("manager type must be user or role")
	}
	subjectID = strings.TrimSpace(subjectID)
	if subjectID == "" || len(subjectID) > 32 {
		return "", "", InventoryInputError("enter a valid Discord ID")
	}
	for _, r := range subjectID {
		if r < '0' || r > '9' {
			return "", "", InventoryInputError("Discord ID must contain only digits")
		}
	}
	return subjectType, subjectID, nil
}

func (s *InventoryService) AddManager(guildID, subjectType, subjectID, addedBy string, now time.Time) error {
	t, id, err := ValidateManagerSubject(subjectType, subjectID)
	if err != nil {
		return err
	}
	return s.Repo.AddManager(guildID, t, id, addedBy, now)
}

func (s *InventoryService) RemoveManager(guildID, subjectType, subjectID string) error {
	t, id, err := ValidateManagerSubject(subjectType, subjectID)
	if err != nil {
		return err
	}
	return s.Repo.RemoveManager(guildID, t, id)
}

// ImportCSV parses an inventory spreadsheet (matching "Inventory - Sheet1.csv":
// Item name, Type, Quantity, Notes, Location) and upserts items by name.
func (s *InventoryService) ImportCSV(r io.Reader, now time.Time) (InventoryImportResult, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1

	header, err := reader.Read()
	if err != nil {
		return InventoryImportResult{}, InventoryInputError("could not read the CSV header")
	}
	if len(header) > 0 {
		header[0] = strings.TrimPrefix(header[0], "\ufeff")
	}

	colName, colCat, colQty, colNotes, colLoc := -1, -1, -1, -1, -1
	setCol := func(dst *int, idx int, label string) error {
		if *dst >= 0 {
			return InventoryInputError("CSV contains duplicate " + label + " columns")
		}
		*dst = idx
		return nil
	}
	for i, raw := range header {
		var colErr error
		switch strings.ToLower(cleanInventoryText(raw)) {
		case "item name", "name", "item":
			colErr = setCol(&colName, i, "item name")
		case "type", "category":
			colErr = setCol(&colCat, i, "category")
		case "quantity", "qty", "count":
			colErr = setCol(&colQty, i, "quantity")
		case "notes", "note", "description":
			colErr = setCol(&colNotes, i, "notes")
		case "location", "loc", "shelf":
			colErr = setCol(&colLoc, i, "location")
		}
		if colErr != nil {
			return InventoryImportResult{}, colErr
		}
	}
	if colName < 0 || colCat < 0 || colQty < 0 || colNotes < 0 || colLoc < 0 {
		return InventoryImportResult{}, InventoryInputError(`CSV must include "Item name", "Type", "Quantity", "Notes", and "Location" columns`)
	}
	requiredCols := max(colName, colCat, colQty, colNotes, colLoc) + 1

	cell := func(row []string, idx int) string {
		if idx < 0 || idx >= len(row) {
			return ""
		}
		return cleanInventoryText(row[idx])
	}

	items := []repository.InventoryItem{}
	seenNames := map[string]struct{}{}
	parseSkipped := 0
	rowNum := 1
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		rowNum++
		if err != nil {
			return InventoryImportResult{}, InventoryInputError("malformed CSV on row " + strconv.Itoa(rowNum))
		}
		allBlank := true
		for _, field := range row {
			if cleanInventoryText(field) != "" {
				allBlank = false
				break
			}
		}
		if allBlank {
			parseSkipped++
			continue
		}
		if len(row) < requiredCols {
			return InventoryImportResult{}, InventoryInputError("row " + strconv.Itoa(rowNum) + " is missing required CSV columns")
		}
		name := cell(row, colName)
		if name == "" {
			parseSkipped++
			continue
		}
		if utf8.RuneCountInString(name) > 150 {
			return InventoryImportResult{}, InventoryInputError("row " + strconv.Itoa(rowNum) + ": item name must be 150 characters or fewer")
		}
		normName := repository.NormalizeInventoryName(name)
		if _, dup := seenNames[normName]; dup {
			return InventoryImportResult{}, InventoryInputError("duplicate item name in CSV: " + name)
		}
		seenNames[normName] = struct{}{}
		category := cell(row, colCat)
		location := cell(row, colLoc)
		notes := cell(row, colNotes)
		qtyRaw := cell(row, colQty)

		qty, qtyExtra, ok := parseCSVQuantity(qtyRaw)
		if !ok {
			parseSkipped++
			continue
		}
		if qtyExtra != "" {
			if qty == nil && location == "" {
				// Handles shifted cells like "Test Leads,,shelf 3,,," where location landed in Quantity.
				location = qtyExtra
			} else if !strings.Contains(strings.ToLower(notes), strings.ToLower(qtyExtra)) {
				if notes == "" {
					notes = qtyExtra
				} else {
					notes = notes + "; " + qtyExtra
				}
			}
		}

		item, err := validateItemInput(InventoryItemInput{
			Name:     name,
			Category: category,
			Quantity: qty,
			Location: location,
			Notes:    notes,
		})
		if err != nil {
			return InventoryImportResult{}, InventoryInputError("row " + strconv.Itoa(rowNum) + ": " + err.Error())
		}
		items = append(items, item)
	}

	created, updated, repoSkipped, err := s.Repo.UpsertItems(items, now)
	if err != nil {
		return InventoryImportResult{}, err
	}
	return InventoryImportResult{Created: created, Updated: updated, Skipped: parseSkipped + repoSkipped}, nil
}

func validCommaGrouping(s string) bool {
	if !strings.Contains(s, ",") {
		return true
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(s, "+"), "-")
	parts := strings.Split(trimmed, ",")
	if len(parts[0]) < 1 || len(parts[0]) > 3 {
		return false
	}
	for _, p := range parts[1:] {
		if len(p) != 3 {
			return false
		}
	}
	return true
}

// parseCSVInt parses a non-negative integer, allowing ASCII thousands commas like "1,000".
// Returns (n, true, true) on a valid count, (0, true, false) when the token looks numeric
// but is negative/out-of-range/decimal/malformed, and (0, false, false) for non-numeric text.
func parseCSVInt(token string) (n int, numeric, ok bool) {
	cleaned := strings.ReplaceAll(token, ",", "")
	if v, err := strconv.Atoi(cleaned); err == nil {
		if !validCommaGrouping(token) {
			return 0, true, false
		}
		return v, true, v >= 0 && v <= 1000000
	} else if errors.Is(err, strconv.ErrRange) {
		return 0, true, false
	}
	if strings.ContainsAny(cleaned, "0123456789") {
		if _, err := strconv.ParseFloat(cleaned, 64); err == nil || errors.Is(err, strconv.ErrRange) {
			return 0, true, false
		}
	}
	return 0, false, false
}

// parseCSVQuantity handles empty values, integers (including "1,000"), leading-integer
// labels like "1 pack", and stray text like "shelf 3". Returns ok=false for invalid numbers.
func parseCSVQuantity(raw string) (qty *int, extra string, ok bool) {
	if raw == "" {
		return nil, "", true
	}
	if n, numeric, valid := parseCSVInt(raw); numeric {
		if !valid {
			return nil, "", false
		}
		return &n, "", true
	}
	fields := strings.Fields(raw)
	if len(fields) >= 2 {
		if n, numeric, valid := parseCSVInt(fields[0]); numeric {
			if !valid {
				return nil, "", false
			}
			return &n, raw, true
		}
	}
	return nil, raw, true
}

// ExportCSV writes the inventory catalog in the same column format as the sheet.
func (s *InventoryService) ExportCSV(w io.Writer) error {
	items, err := s.Repo.ListItems()
	if err != nil {
		return err
	}
	writer := csv.NewWriter(w)
	if err := writer.Write([]string{"Item name", "Type", "Quantity", "Notes", "Location"}); err != nil {
		return err
	}
	for _, it := range items {
		qty := ""
		if it.Quantity != nil {
			qty = strconv.Itoa(*it.Quantity)
		}
		if err := writer.Write([]string{it.Name, it.Category, qty, it.Notes, it.Location}); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}
