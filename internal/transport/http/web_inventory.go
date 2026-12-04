package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"office/internal/repository"
	"office/internal/service"
)

type inventoryItemJSON struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Category  string `json:"category"`
	Quantity  *int   `json:"quantity"`
	Loaned    int    `json:"loaned"`
	Available *int   `json:"available"`
	Location  string `json:"location"`
	Notes     string `json:"notes"`
}

func toInventoryItemJSON(it repository.InventoryItem) inventoryItemJSON {
	return inventoryItemJSON{
		ID:        it.ID,
		Name:      it.Name,
		Category:  it.Category,
		Quantity:  it.Quantity,
		Loaned:    it.Loaned,
		Available: it.Available(),
		Location:  it.Location,
		Notes:     it.Notes,
	}
}

type inventoryLoanJSON struct {
	ID              int64  `json:"id"`
	ItemID          *int64 `json:"item_id"`
	ItemName        string `json:"item_name"`
	Quantity        int    `json:"quantity"`
	BorrowerName    string `json:"borrower_name"`
	BorrowerContact string `json:"borrower_contact"`
	Notes           string `json:"notes"`
	DueDate         string `json:"due_date"`
	LentByID        string `json:"lent_by_id"`
	LentByName      string `json:"lent_by_name"`
	LentAt          string `json:"lent_at"`
	ReturnedByID    string `json:"returned_by_id,omitempty"`
	ReturnedByName  string `json:"returned_by_name,omitempty"`
	ReturnedAt      string `json:"returned_at,omitempty"`
}

func toInventoryLoanJSON(l repository.InventoryLoan) inventoryLoanJSON {
	out := inventoryLoanJSON{
		ID:              l.ID,
		ItemID:          l.ItemID,
		ItemName:        l.ItemName,
		Quantity:        l.Quantity,
		BorrowerName:    l.BorrowerName,
		BorrowerContact: l.BorrowerContact,
		Notes:           l.Notes,
		DueDate:         l.DueDate,
		LentByID:        l.LentByID,
		LentByName:      l.LentByName,
		LentAt:          l.LentAt.UTC().Format(time.RFC3339),
		ReturnedByID:    l.ReturnedByID,
		ReturnedByName:  l.ReturnedByName,
	}
	if l.ReturnedAt != nil {
		out.ReturnedAt = l.ReturnedAt.UTC().Format(time.RFC3339)
	}
	return out
}

type inventoryManagerJSON struct {
	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	Name        string `json:"name"`
	CreatedAt   string `json:"created_at"`
}

type guildRoleOptionJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (a *webApp) resolveInventoryAccess(u *webUser) error {
	if u == nil || u.Admin || a.cfg.Inventory == nil {
		return nil
	}
	canManage, err := a.cfg.Inventory.CanManage(a.cfg.GuildID, u.ID, u.Roles, false)
	if err != nil {
		return err
	}
	u.Inventory = canManage
	return nil
}

func (a *webApp) serveInventoryAPI(w http.ResponseWriter, r *http.Request, u *webUser, parts []string) {
	svc := a.cfg.Inventory
	if svc == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Inventory is unavailable.")
		return
	}
	now := a.now()
	fail := func(err error) {
		var input service.InventoryInputError
		switch {
		case errors.As(err, &input):
			writeJSONError(w, http.StatusBadRequest, service.InventoryErrorMessage(err))
		case errors.Is(err, service.ErrInventoryPermission):
			writeJSONError(w, http.StatusForbidden, service.InventoryErrorMessage(err))
		case errors.Is(err, repository.ErrInventoryNotFound), errors.Is(err, repository.ErrLoanNotFound):
			writeJSONError(w, http.StatusNotFound, service.InventoryErrorMessage(err))
		case errors.Is(err, repository.ErrDuplicateItemName),
			errors.Is(err, repository.ErrInsufficientStock),
			errors.Is(err, repository.ErrQuantityBelowLoaned),
			errors.Is(err, repository.ErrItemHasActiveLoans),
			errors.Is(err, repository.ErrLoanAlreadyReturned):
			writeJSONError(w, http.StatusConflict, service.InventoryErrorMessage(err))
		default:
			log.Error("web inventory action failed", "err", err)
			writeJSONError(w, http.StatusInternalServerError, "Couldn't save the change. Please try again.")
		}
	}
	readBody := func(v any) bool {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := json.NewDecoder(r.Body).Decode(v); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid request.")
			return false
		}
		return true
	}
	requireManager := func() bool {
		if !u.Inventory {
			writeJSONError(w, http.StatusForbidden, service.InventoryErrorMessage(service.ErrInventoryPermission))
			return false
		}
		return true
	}
	requireAdmin := func() bool {
		if !u.Admin {
			writeJSONError(w, http.StatusForbidden, "Only server admins can manage inventory access.")
			return false
		}
		return true
	}

	switch {
	// ---- Catalog items ----
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "items":
		items, err := svc.ListItems()
		if err != nil {
			fail(err)
			return
		}
		out := make([]inventoryItemJSON, 0, len(items))
		catSet := map[string]struct{}{}
		for _, it := range items {
			out = append(out, toInventoryItemJSON(it))
			if it.Category != "" {
				catSet[it.Category] = struct{}{}
			}
		}
		categories := make([]string, 0, len(catSet))
		for c := range catSet {
			categories = append(categories, c)
		}
		slices.SortFunc(categories, func(a, b string) int {
			return strings.Compare(strings.ToLower(a), strings.ToLower(b))
		})
		writeWebJSON(w, http.StatusOK, map[string]any{"items": out, "categories": categories})

	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "items":
		if !requireManager() {
			return
		}
		var body struct {
			Name     string `json:"name"`
			Category string `json:"category"`
			Quantity *int   `json:"quantity"`
			Location string `json:"location"`
			Notes    string `json:"notes"`
		}
		if !readBody(&body) {
			return
		}
		created, err := svc.CreateItem(service.InventoryItemInput{
			Name:     body.Name,
			Category: body.Category,
			Quantity: body.Quantity,
			Location: body.Location,
			Notes:    body.Notes,
		}, now)
		if err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusCreated, map[string]any{"item": toInventoryItemJSON(*created)})

	case r.Method == http.MethodPut && len(parts) == 2 && parts[0] == "items":
		if !requireManager() {
			return
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "Invalid item ID.")
			return
		}
		var body struct {
			Name     string `json:"name"`
			Category string `json:"category"`
			Quantity *int   `json:"quantity"`
			Location string `json:"location"`
			Notes    string `json:"notes"`
		}
		if !readBody(&body) {
			return
		}
		updated, err := svc.UpdateItem(id, service.InventoryItemInput{
			Name:     body.Name,
			Category: body.Category,
			Quantity: body.Quantity,
			Location: body.Location,
			Notes:    body.Notes,
		}, now)
		if err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"item": toInventoryItemJSON(*updated)})

	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "items":
		if !requireManager() {
			return
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "Invalid item ID.")
			return
		}
		if err := svc.DeleteItem(id); err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"deleted": true})

	// ---- CSV import / export ----
	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "import":
		if !requireManager() {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Could not read uploaded file.")
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Choose a CSV file to import.")
			return
		}
		defer file.Close()
		result, err := svc.ImportCSV(file, now)
		if err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusOK, result)

	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "export":
		if !requireManager() {
			return
		}
		var buf bytes.Buffer
		if err := svc.ExportCSV(&buf); err != nil {
			fail(err)
			return
		}
		filename := "inventory_" + service.BookingDay(now).Format("2006-01-02") + ".csv"
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())

	// ---- Hardware loans ----
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "loans":
		if !requireManager() {
			return
		}
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		loans, err := svc.ListLoans(status)
		if err != nil {
			fail(err)
			return
		}
		out := make([]inventoryLoanJSON, 0, len(loans))
		for _, l := range loans {
			out = append(out, toInventoryLoanJSON(l))
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"loans": out})

	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "loans":
		if !requireManager() {
			return
		}
		var body struct {
			ItemID          int64  `json:"item_id"`
			Quantity        int    `json:"quantity"`
			BorrowerName    string `json:"borrower_name"`
			BorrowerContact string `json:"borrower_contact"`
			DueDate         string `json:"due_date"`
			Notes           string `json:"notes"`
		}
		if !readBody(&body) {
			return
		}
		created, err := svc.LendItem(service.InventoryLoanInput{
			ItemID:          body.ItemID,
			Quantity:        body.Quantity,
			BorrowerName:    body.BorrowerName,
			BorrowerContact: body.BorrowerContact,
			DueDate:         body.DueDate,
			Notes:           body.Notes,
		}, u.ID, u.Name, now)
		if err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusCreated, map[string]any{"loan": toInventoryLoanJSON(*created)})

	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "loans" && parts[2] == "return":
		if !requireManager() {
			return
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "Invalid loan ID.")
			return
		}
		returned, err := svc.ReturnLoan(id, u.ID, u.Name, now)
		if err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"loan": toInventoryLoanJSON(*returned)})

	// ---- Access / managers (Admin only) ----
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "managers":
		if !requireAdmin() {
			return
		}
		managers, err := svc.ListManagers(a.cfg.GuildID)
		if err != nil {
			fail(err)
			return
		}
		roleNames := map[string]string{}
		roles := []guildRoleOptionJSON{}
		if g, err := a.auth.guildInfo(r.Context()); err == nil {
			for _, role := range g.Roles {
				name := strings.TrimSpace(role.Name)
				if name == "" {
					name = role.ID
				}
				roleNames[role.ID] = name
				if role.ID != a.cfg.GuildID {
					roles = append(roles, guildRoleOptionJSON{ID: role.ID, Name: name})
				}
			}
			slices.SortFunc(roles, func(a, b guildRoleOptionJSON) int {
				return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
			})
		}
		out := make([]inventoryManagerJSON, 0, len(managers))
		for _, m := range managers {
			name := m.SubjectID
			if m.SubjectType == service.InventorySubjectRole {
				if rn, ok := roleNames[m.SubjectID]; ok {
					name = "@" + rn
				}
			} else {
				name = a.auth.memberName(r.Context(), m.SubjectID)
			}
			out = append(out, inventoryManagerJSON{
				SubjectType: m.SubjectType,
				SubjectID:   m.SubjectID,
				Name:        name,
				CreatedAt:   m.CreatedAt.UTC().Format(time.RFC3339),
			})
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"managers": out, "roles": roles})

	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "managers":
		if !requireAdmin() {
			return
		}
		var body struct {
			SubjectType string `json:"subject_type"`
			SubjectID   string `json:"subject_id"`
		}
		if !readBody(&body) {
			return
		}
		subjectType, subjectID, err := service.ValidateManagerSubject(body.SubjectType, body.SubjectID)
		if err != nil {
			fail(err)
			return
		}
		if subjectType == service.InventorySubjectUser {
			if _, err := a.auth.member(r.Context(), subjectID); err != nil {
				if errors.Is(err, errNotMember) {
					writeJSONError(w, http.StatusBadRequest, "That Discord user isn't in the exec server.")
					return
				}
				writeJSONError(w, http.StatusServiceUnavailable, "Discord is unavailable. Try again in a minute.")
				return
			}
		} else {
			g, err := a.auth.guildInfo(r.Context())
			if err != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "Discord is unavailable. Try again in a minute.")
				return
			}
			found := false
			for _, role := range g.Roles {
				if role.ID == subjectID && role.ID != a.cfg.GuildID {
					found = true
					break
				}
			}
			if !found {
				writeJSONError(w, http.StatusBadRequest, "Choose a role from the exec server.")
				return
			}
		}
		if err := svc.AddManager(a.cfg.GuildID, subjectType, subjectID, u.ID, now); err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusCreated, map[string]any{"added": true})

	case r.Method == http.MethodDelete && len(parts) == 3 && parts[0] == "managers":
		if !requireAdmin() {
			return
		}
		if err := svc.RemoveManager(a.cfg.GuildID, parts[1], parts[2]); err != nil {
			fail(err)
			return
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"removed": true})

	default:
		writeJSONError(w, http.StatusNotFound, "Not found.")
	}
}
