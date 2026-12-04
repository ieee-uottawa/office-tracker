package http

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWebInventoryPermissionsAndFlow(t *testing.T) {
	h := newWebHarness(t)

	alice, aliceCSRF := h.client("alice")
	mouadByID, mouadIDCSRF := h.client("100000001")
	mouadByRole, mouadRoleCSRF := h.client("100000002")
	admin, adminCSRF := h.client("admin")

	// Signed-in exec member can view /inventory read-only and list catalog items.
	res, err := alice.Get(h.server.URL + "/inventory")
	require.NoError(t, err)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, string(body), "Inventory")
	require.NotContains(t, string(body), `data-action="item-new"`, "non-managers do not see write controls")

	// Non-managers are blocked from every write, loan, import/export, and access endpoint.
	status, _ := h.do(alice, "POST", "/api/web/inventory/items", aliceCSRF, map[string]any{"name": "Pi"})
	require.Equal(t, http.StatusForbidden, status)
	status, _ = h.do(alice, "GET", "/api/web/inventory/loans?status=active", "", nil)
	require.Equal(t, http.StatusForbidden, status)
	status, _ = h.do(alice, "GET", "/api/web/inventory/export", "", nil)
	require.Equal(t, http.StatusForbidden, status)
	status, _ = h.do(alice, "GET", "/api/web/inventory/managers", "", nil)
	require.Equal(t, http.StatusForbidden, status)

	// CSRF is required for mutations even as admin.
	status, _ = h.do(admin, "POST", "/api/web/inventory/items", "", map[string]any{"name": "Pi"})
	require.Equal(t, http.StatusForbidden, status)

	// Admin creates an item and grants inventory access to Mouad (by user ID) and the Director role.
	qty := 5
	status, out := h.do(admin, "POST", "/api/web/inventory/items", adminCSRF, map[string]any{
		"name": "Raspberry Pi 5", "category": "Hardware", "quantity": qty, "location": "3e - Locker 3",
	})
	require.Equal(t, http.StatusCreated, status, out)
	itemID := int64(out["item"].(map[string]any)["id"].(float64))

	// Admin lists roles & grants access.
	status, out = h.do(admin, "GET", "/api/web/inventory/managers", "", nil)
	require.Equal(t, http.StatusOK, status)
	require.NotEmpty(t, out["roles"])

	// Invalid user ID not in exec server is rejected.
	status, _ = h.do(admin, "POST", "/api/web/inventory/managers", adminCSRF, map[string]any{"subject_type": "user", "subject_id": "999999999"})
	require.Equal(t, http.StatusBadRequest, status)

	status, _ = h.do(admin, "POST", "/api/web/inventory/managers", adminCSRF, map[string]any{"subject_type": "user", "subject_id": "100000001"})
	require.Equal(t, http.StatusCreated, status)
	status, _ = h.do(admin, "POST", "/api/web/inventory/managers", adminCSRF, map[string]any{"subject_type": "role", "subject_id": "999000111"})
	require.Equal(t, http.StatusCreated, status)

	// Both Mouad (by user ID) and the Director role holder now have inventory control,
	// but neither can access /admin or manage inventory access.
	res, err = mouadByID.Get(h.server.URL + "/inventory")
	require.NoError(t, err)
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, string(body), `data-action="item-new"`)
	require.NotContains(t, string(body), `data-tab="access"`, "only admins see the Access tab")

	res, err = mouadByID.Get(h.server.URL + "/admin")
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, http.StatusForbidden, res.StatusCode)

	status, _ = h.do(mouadByID, "GET", "/api/web/inventory/managers", "", nil)
	require.Equal(t, http.StatusForbidden, status)

	// Mouad lends 2 Raspberry Pi 5s to Quinn.
	status, out = h.do(mouadByID, "POST", "/api/web/inventory/loans", mouadIDCSRF, map[string]any{
		"item_id": itemID, "quantity": 2, "borrower_name": "Quinn", "borrower_contact": "@quinn", "due_date": "2026-12-10",
	})
	require.Equal(t, http.StatusCreated, status, out)
	loanID := int64(out["loan"].(map[string]any)["id"].(float64))

	// Regular exec member sees updated stock (3 available, 2 loaned) without borrower details.
	status, out = h.do(alice, "GET", "/api/web/inventory/items", "", nil)
	require.Equal(t, http.StatusOK, status)
	items := out["items"].([]any)
	require.Len(t, items, 1)
	first := items[0].(map[string]any)
	require.Equal(t, float64(3), first["available"])
	require.Equal(t, float64(2), first["loaned"])

	// Director role holder can mark the loan returned.
	status, out = h.do(mouadByRole, "POST", "/api/web/inventory/loans/"+itoa(loanID)+"/return", mouadRoleCSRF, nil)
	require.Equal(t, http.StatusOK, status, out)
	require.NotEmpty(t, out["loan"].(map[string]any)["returned_at"])

	// CSV import via multipart upload works for Mouad.
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fw, err := mw.CreateFormFile("file", "inventory.csv")
	require.NoError(t, err)
	_, _ = fw.Write([]byte("Item name,Type,Quantity,Notes,Location\nMultimeter,Hardware,3,,3c\n"))
	require.NoError(t, mw.Close())
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/web/inventory/import", &form)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-CSRF-Token", mouadIDCSRF)
	res, err = mouadByID.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	res.Body.Close()

	// Export CSV works for Mouad.
	res, err = mouadByID.Get(h.server.URL + "/api/web/inventory/export")
	require.NoError(t, err)
	exported, _ := io.ReadAll(res.Body)
	res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, string(exported), "Multimeter,Hardware,3,,3c")

	// Revoking Mouad's user grant immediately removes their inventory write access.
	status, _ = h.do(admin, "DELETE", "/api/web/inventory/managers/user/100000001", adminCSRF, nil)
	require.Equal(t, http.StatusOK, status)
	status, _ = h.do(mouadByID, "POST", "/api/web/inventory/items", mouadIDCSRF, map[string]any{"name": "Nope"})
	require.Equal(t, http.StatusForbidden, status)
}
