// Inventory catalog, hardware loans, CSV import/export, and access management.
;(function () {
  'use strict'
  const { api, toast, escapeHTML: esc } = window.Office
  const CFG = window.OFFICE || {}
  const USER = CFG.user || {}
  const CAN_MANAGE = Boolean(USER.inventory)
  const IS_ADMIN = Boolean(USER.admin)
  const $ = (sel, root = document) => root.querySelector(sel)
  const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel))

  const TZ = 'America/Toronto'
  const dayFmt = new Intl.DateTimeFormat('en-CA', { timeZone: TZ, month: 'short', day: 'numeric' })
  const dateFmt = new Intl.DateTimeFormat('en-CA', { timeZone: TZ, year: 'numeric', month: 'short', day: 'numeric' })
  const yearFmt = new Intl.DateTimeFormat('en-CA', { timeZone: TZ, year: 'numeric' })

  const count = (v) => (Number(v) || 0).toLocaleString('en-CA')
  const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many || one + 's'}`
  const emptyRow = (cols, text) => `<tr class="hover:bg-transparent"><td colspan="${cols}" class="py-8 text-muted-foreground">${esc(text)}</td></tr>`

  function fmtDate(iso) {
    if (!iso) return '—'
    const d = new Date(iso)
    if (isNaN(d.getTime())) return '—'
    return yearFmt.format(d) === yearFmt.format(new Date()) ? dayFmt.format(d) : dateFmt.format(d)
  }

  function fmtYMD(ymd) {
    if (!ymd) return '—'
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(ymd)
    if (!m) return ymd
    const d = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3], 12))
    const thisYear = (CFG.today || '').slice(0, 4)
    return m[1] === thisYear ? dayFmt.format(d) : dateFmt.format(d)
  }

  // ---- busy state and two-step confirm ----

  async function busy(root, fn) {
    const buttons = $$('button', root).filter((b) => !b.disabled)
    buttons.forEach((b) => { b.disabled = true })
    try {
      return await fn()
    } finally {
      buttons.forEach((b) => { b.disabled = false })
    }
  }

  function disarm(btn) {
    if (btn.dataset.armed !== '1') return
    btn.dataset.armed = ''
    btn.textContent = btn.dataset.label
    btn.classList.remove('border-foreground', 'font-semibold')
    clearTimeout(btn._disarm)
  }

  function confirmed(btn) {
    if (!btn.hasAttribute('data-confirm')) return true
    if (btn.dataset.armed === '1') { disarm(btn); return true }
    $$('[data-confirm][data-armed="1"]').forEach(disarm)
    btn.dataset.label = btn.textContent
    btn.dataset.armed = '1'
    btn.textContent = btn.dataset.confirm || 'Confirm'
    btn.classList.add('border-foreground', 'font-semibold')
    btn._disarm = setTimeout(() => disarm(btn), 4000)
    return false
  }

  document.addEventListener('focusout', (e) => {
    const b = e.target.closest && e.target.closest('[data-confirm]')
    if (b && !b.contains(e.relatedTarget)) setTimeout(() => disarm(b), 150)
  })

  // ---- drawers ----

  let lastFocus = null
  function openDrawer(name, focusSelector) {
    const d = $(`[data-drawer="${name}"]`)
    if (!d) return
    lastFocus = document.activeElement
    d.hidden = false
    document.body.style.overflow = 'hidden'
    const errEl = $('[data-form-error]', d)
    if (errEl) errEl.textContent = ''
    const target = (focusSelector && $(focusSelector, d)) || $('input:not([type=hidden]):not([readonly]), select', d)
    if (target) setTimeout(() => target.focus(), 0)
  }

  function closeDrawer() {
    $$('[data-drawer]').forEach((d) => { d.hidden = true; $$('[data-confirm]', d).forEach(disarm) })
    document.body.style.overflow = ''
    if (lastFocus && lastFocus.focus) lastFocus.focus()
  }

  const openDrawerEl = () => $$('[data-drawer]').find((d) => !d.hidden)

  document.addEventListener('click', (e) => {
    if (e.target.closest('[data-drawer-close]')) closeDrawer()
  })

  document.addEventListener('keydown', (e) => {
    const d = openDrawerEl()
    if (!d) return
    if (e.key === 'Escape') { e.preventDefault(); closeDrawer(); return }
    if (e.key !== 'Tab') return
    const focusable = $$('a[href], button:not(:disabled), input:not([type=hidden]):not(:disabled), select:not(:disabled), textarea:not(:disabled)', d)
      .filter((el) => el.offsetParent !== null)
    if (!focusable.length) return
    const first = focusable[0], last = focusable[focusable.length - 1]
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus() }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus() }
  })

  // ---- state ----

  const state = {
    tab: 'catalog',
    items: [],
    categories: [],
    activeLoans: [],
    returnedLoans: [],
    loanView: 'active',
    managers: [],
    roles: [],
  }

  // ---- stats ----

  function renderStats() {
    const itemsEl = $('[data-stat="items"]')
    const unitsEl = $('[data-stat="units"]')
    const loanedEl = $('[data-stat="loaned"]')
    const overdueEl = $('[data-stat="overdue"]')

    let trackedUnits = 0
    let loanedUnits = 0
    for (const it of state.items) {
      if (it.quantity != null) trackedUnits += it.quantity
      loanedUnits += it.loaned || 0
    }
    if (itemsEl) itemsEl.textContent = count(state.items.length)
    if (unitsEl) unitsEl.textContent = count(trackedUnits)
    if (loanedEl) loanedEl.textContent = count(loanedUnits)

    if (overdueEl) {
      const today = CFG.today || ''
      const overdue = state.activeLoans.filter((l) => l.due_date && today && l.due_date < today).length
      overdueEl.textContent = count(overdue)
    }

    const badge = $('[data-loans-badge]')
    if (badge) badge.textContent = state.activeLoans.length ? `(${count(state.activeLoans.length)})` : ''
  }

  // ---- tabs (manager/admin only) ----

  const tabs = $$('[data-tab]')
  const panels = $$('[data-panel]')

  function selectTab(name, updateHash) {
    if (!tabs.length) return
    const valid = tabs.some((t) => t.dataset.tab === name)
    state.tab = valid ? name : 'catalog'
    tabs.forEach((t) => {
      const active = t.dataset.tab === state.tab
      t.setAttribute('aria-selected', String(active))
      t.tabIndex = active ? 0 : -1
    })
    panels.forEach((p) => { p.hidden = p.dataset.panel !== state.tab })
    if (updateHash && location.hash !== '#' + state.tab) {
      history.replaceState(null, '', '#' + state.tab)
    }
    if (state.tab === 'loans') loadLoans(state.loanView)
    if (state.tab === 'access' && IS_ADMIN) loadManagers()
  }

  if (tabs.length) {
    tabs.forEach((t) => {
      t.addEventListener('click', (e) => { e.preventDefault(); selectTab(t.dataset.tab, true) })
      t.addEventListener('keydown', (e) => {
        const idx = tabs.indexOf(t)
        if (e.key === 'ArrowRight') { e.preventDefault(); const next = tabs[(idx + 1) % tabs.length]; next.focus(); selectTab(next.dataset.tab, true) }
        else if (e.key === 'ArrowLeft') { e.preventDefault(); const prev = tabs[(idx - 1 + tabs.length) % tabs.length]; prev.focus(); selectTab(prev.dataset.tab, true) }
      })
    })
    window.addEventListener('hashchange', () => selectTab(location.hash.slice(1) || 'catalog', false))
  }

  // ---- catalog ----

  const catalogForm = $('[data-catalog-filters]')

  function updateCategoryOptions() {
    const select = $('#inv-category')
    const current = select.value
    const hasUncat = state.items.some((it) => !it.category)
    let html = '<option value="">All categories</option>'
    for (const c of state.categories) {
      html += `<option value="${esc(c)}">${esc(c)}</option>`
    }
    if (hasUncat) html += '<option value="__none__">Uncategorized</option>'
    select.innerHTML = html
    if ([...select.options].some((o) => o.value === current)) select.value = current

    const datalist = $('[data-category-list]')
    if (datalist) {
      datalist.innerHTML = state.categories.map((c) => `<option value="${esc(c)}"></option>`).join('')
    }
  }

  function filteredItems() {
    const f = catalogForm.elements
    const q = f.search.value.trim().toLowerCase()
    const cat = f.category.value
    const status = f.status.value
    return state.items.filter((it) => {
      if (cat === '__none__' && it.category) return false
      if (cat && cat !== '__none__' && it.category !== cat) return false
      if (status === 'available' && it.quantity != null && it.available <= 0) return false
      if (status === 'loaned' && !(it.loaned > 0)) return false
      if (status === 'out' && !(it.quantity != null && it.available <= 0)) return false
      if (q) {
        const hay = `${it.name} ${it.category} ${it.location} ${it.notes}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }

  function stockCell(it) {
    if (it.quantity == null) {
      const loanedNote = it.loaned > 0 ? `<div class="kicker mt-0.5 text-primary">${count(it.loaned)} out</div>` : ''
      return `<span class="font-mono text-muted-foreground">—</span>${loanedNote}`
    }
    if (it.loaned > 0) {
      const tone = it.available <= 0 ? 'text-muted-foreground' : ''
      return `<div class="font-mono tabular-nums ${tone}">${count(it.available)} / ${count(it.quantity)}</div>
        <div class="kicker mt-0.5 text-primary">${count(it.loaned)} out</div>`
    }
    if (it.quantity === 0) {
      return `<span class="kicker text-muted-foreground">Out</span>`
    }
    return `<span class="font-mono tabular-nums">${count(it.quantity)}</span>`
  }

  function renderCatalog() {
    const tbody = $('[data-items]')
    const cols = CAN_MANAGE ? 5 : 4
    const rows = filteredItems()
    const meta = $('[data-catalog-meta]')
    if (meta) {
      meta.textContent = rows.length === state.items.length
        ? plural(state.items.length, 'item')
        : `${count(rows.length)} of ${plural(state.items.length, 'item')}`
    }
    if (!rows.length) {
      const msg = state.items.length ? 'No items match those filters.' : (CAN_MANAGE ? 'No items yet. Add an item or import a CSV.' : 'No items in the inventory yet.')
      tbody.innerHTML = emptyRow(cols, msg)
      return
    }
    tbody.innerHTML = rows.map((it) => {
      const canLend = it.quantity == null || it.available > 0
      const notes = it.notes ? `<div class="mt-0.5 text-xs text-muted-foreground">${esc(it.notes)}</div>` : ''
      const actions = CAN_MANAGE ? `<td class="pr-0 whitespace-nowrap">
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-outline btn-sm" data-lend-item="${it.id}" ${canLend ? '' : 'disabled'}>Lend</button>
          <button type="button" class="btn btn-ghost btn-sm" data-edit-item="${it.id}">Edit</button>
        </div>
      </td>` : ''
      return `<tr>
        <td class="min-w-[14rem]"><div class="font-medium">${esc(it.name)}</div>${notes}</td>
        <td class="whitespace-nowrap text-muted-foreground">${esc(it.category || '—')}</td>
        <td class="min-w-[10rem] text-muted-foreground">${esc(it.location || '—')}</td>
        <td class="whitespace-nowrap text-right">${stockCell(it)}</td>
        ${actions}
      </tr>`
    }).join('')
  }

  async function loadItems() {
    const tbody = $('[data-items]')
    try {
      const data = await api('/api/web/inventory/items')
      state.items = Array.isArray(data.items) ? data.items : []
      state.categories = Array.isArray(data.categories) ? data.categories : []
      updateCategoryOptions()
      renderCatalog()
      renderStats()
    } catch (err) {
      tbody.innerHTML = emptyRow(CAN_MANAGE ? 5 : 4, err.message)
    }
  }

  catalogForm.addEventListener('input', () => renderCatalog())
  catalogForm.addEventListener('change', () => renderCatalog())
  catalogForm.addEventListener('submit', (e) => { e.preventDefault(); renderCatalog() })
  catalogForm.addEventListener('reset', () => setTimeout(renderCatalog, 0))

  // ---- item drawer (managers) ----

  const itemForm = $('[data-item-form]')
  function openItemDrawer(item) {
    if (!itemForm) return
    const f = itemForm.elements
    f.id.value = item ? item.id : ''
    f.name.value = item ? item.name : ''
    f.category.value = item ? item.category || '' : ''
    f.quantity.value = item && item.quantity != null ? String(item.quantity) : ''
    f.location.value = item ? item.location || '' : ''
    f.notes.value = item ? item.notes || '' : ''
    $('[data-item-form-title]').textContent = item ? 'Edit item' : 'Add item'
    const delBtn = $('[data-action="item-delete-current"]', itemForm)
    const noteEl = $('[data-item-loan-note]', itemForm)
    if (item) {
      delBtn.hidden = false
      delBtn.disabled = item.loaned > 0
      noteEl.textContent = item.loaned > 0
        ? `${plural(item.loaned, 'unit')} currently on loan. Return active loans before deleting or lowering stock below ${count(item.loaned)}.`
        : ''
    } else {
      delBtn.hidden = true
      delBtn.disabled = false
      noteEl.textContent = ''
    }
    openDrawer('item', '#item-name')
  }

  if (itemForm) {
    itemForm.addEventListener('submit', async (e) => {
      e.preventDefault()
      const f = itemForm.elements
      const error = $('[data-form-error]', itemForm)
      const name = f.name.value.trim()
      if (!name) { error.textContent = 'Enter an item name.'; return }
      let quantity = null
      if (f.quantity.validity && f.quantity.validity.badInput) {
        error.textContent = 'Quantity must be a whole number (0 or more).'
        return
      }
      const qRaw = f.quantity.value.trim()
      if (qRaw !== '') {
        const parsed = Number(qRaw)
        if (!Number.isInteger(parsed) || parsed < 0) {
          error.textContent = 'Quantity must be a whole number (0 or more).'
          return
        }
        quantity = parsed
      }
      const body = {
        name,
        category: f.category.value.trim(),
        quantity,
        location: f.location.value.trim(),
        notes: f.notes.value.trim(),
      }
      const id = f.id.value
      error.textContent = ''
      await busy(itemForm, async () => {
        try {
          if (id) {
            await api(`/api/web/inventory/items/${id}`, { method: 'PUT', body })
            toast('Item updated')
          } else {
            await api('/api/web/inventory/items', { method: 'POST', body })
            toast('Item added')
          }
          closeDrawer()
          await loadItems()
        } catch (err) {
          error.textContent = err.message
        }
      })
    })

    $('[data-action="item-delete-current"]', itemForm).addEventListener('click', async (e) => {
      const btn = e.currentTarget
      const id = itemForm.elements.id.value
      if (!id || !confirmed(btn)) return
      const error = $('[data-form-error]', itemForm)
      error.textContent = ''
      await busy(itemForm, async () => {
        try {
          await api(`/api/web/inventory/items/${id}`, { method: 'DELETE' })
          toast('Item deleted')
          closeDrawer()
          await loadItems()
        } catch (err) {
          error.textContent = err.message
        }
      })
    })
  }

  // ---- lend drawer (managers) ----

  const loanForm = $('[data-loan-form]')

  function updateLoanStockHint() {
    if (!loanForm) return
    const itemID = Number(loanForm.elements.item_id.value)
    const item = state.items.find((i) => i.id === itemID)
    const hint = $('[data-loan-stock-hint]', loanForm)
    const qtyInput = loanForm.elements.quantity
    if (!item) {
      hint.textContent = ''
      qtyInput.removeAttribute('max')
      return
    }
    if (item.quantity == null) {
      hint.textContent = item.loaned > 0 ? `Uncounted stock · ${count(item.loaned)} currently out` : 'Uncounted stock'
      qtyInput.removeAttribute('max')
    } else {
      hint.textContent = `${count(item.available)} of ${count(item.quantity)} available${item.location ? ' · ' + item.location : ''}`
      qtyInput.max = String(Math.max(1, item.available))
      if (Number(qtyInput.value) > item.available && item.available > 0) qtyInput.value = String(item.available)
    }
  }

  function openLoanDrawer(preselectItemID) {
    if (!loanForm) return
    const lendable = state.items.filter((it) => it.quantity == null || it.available > 0)
    if (!lendable.length) {
      toast('No available items to lend')
      return
    }
    const select = loanForm.elements.item_id
    const options = lendable.map((it) => {
      const stock = it.quantity == null ? 'uncounted' : `${count(it.available)} avail.`
      return `<option value="${it.id}">${esc(it.name)} (${esc(stock)})</option>`
    }).join('')
    select.innerHTML = '<option value="">Choose an item…</option>' + options
    if (preselectItemID && lendable.some((it) => it.id === preselectItemID)) {
      select.value = String(preselectItemID)
    } else {
      select.value = ''
    }
    loanForm.elements.quantity.value = '1'
    loanForm.elements.borrower_name.value = ''
    loanForm.elements.borrower_contact.value = ''
    loanForm.elements.due_date.value = ''
    loanForm.elements.notes.value = ''
    updateLoanStockHint()
    openDrawer('loan', preselectItemID ? '#loan-borrower' : '#loan-item')
  }

  if (loanForm) {
    loanForm.elements.item_id.addEventListener('change', updateLoanStockHint)
    loanForm.addEventListener('submit', async (e) => {
      e.preventDefault()
      const f = loanForm.elements
      const error = $('[data-form-error]', loanForm)
      const itemID = Number(f.item_id.value)
      const qty = Number(f.quantity.value)
      const borrower = f.borrower_name.value.trim()
      if (!itemID) { error.textContent = 'Choose an item.'; return }
      if (!Number.isInteger(qty) || qty < 1) { error.textContent = 'Quantity must be at least 1.'; return }
      if (!borrower) { error.textContent = "Enter the borrower's name."; return }
      error.textContent = ''
      await busy(loanForm, async () => {
        try {
          await api('/api/web/inventory/loans', {
            method: 'POST',
            body: {
              item_id: itemID,
              quantity: qty,
              borrower_name: borrower,
              borrower_contact: f.borrower_contact.value.trim(),
              due_date: f.due_date.value.trim(),
              notes: f.notes.value.trim(),
            },
          })
          toast('Loan recorded')
          closeDrawer()
          await Promise.all([loadItems(), loadLoans('active')])
          if (state.loanView === 'returned' && state.tab === 'loans') renderLoans()
        } catch (err) {
          error.textContent = err.message
        }
      })
    })
  }

  // ---- catalog click actions + CSV import ----

  const catalogPanel = $('#panel-catalog')
  if (catalogPanel && CAN_MANAGE) {
    catalogPanel.addEventListener('click', (e) => {
      const btn = e.target.closest('button')
      if (!btn) return
      const d = btn.dataset
      if (d.action === 'item-new') openItemDrawer(null)
      else if (d.action === 'loan-new') openLoanDrawer(null)
      else if (d.action === 'csv-import') $('[data-csv-file]').click()
      else if (d.editItem) openItemDrawer(state.items.find((it) => it.id === Number(d.editItem)))
      else if (d.lendItem) openLoanDrawer(Number(d.lendItem))
    })

    $('[data-csv-file]').addEventListener('change', async (e) => {
      const file = e.target.files[0]
      if (!file) return
      const data = new FormData()
      data.append('file', file)
      await busy(catalogPanel, async () => {
        try {
          const res = await fetch('/api/web/inventory/import', {
            method: 'POST',
            body: data,
            credentials: 'same-origin',
            headers: { Accept: 'application/json', 'X-CSRF-Token': CFG.csrf || '' },
          })
          if (res.status === 401) { location.href = '/login?next=' + encodeURIComponent(location.pathname); return }
          const type = res.headers.get('Content-Type') || ''
          const out = type.includes('application/json') ? await res.json() : await res.text()
          if (!res.ok) throw new Error((out && out.error) || (typeof out === 'string' && out.trim()) || 'Import failed.')
          const parts = []
          if (out.created) parts.push(`${count(out.created)} added`)
          if (out.updated) parts.push(`${count(out.updated)} updated`)
          if (out.skipped) parts.push(`${count(out.skipped)} skipped`)
          toast(parts.length ? `CSV imported: ${parts.join(', ')}` : 'No items found in CSV')
          await loadItems()
        } catch (err) {
          toast(err.message)
        }
      })
      e.target.value = ''
    })
  }

  // ---- loans panel (managers) ----

  const loansPanel = $('[data-panel="loans"]')

  function renderLoans() {
    if (!loansPanel) return
    const head = $('[data-loans-head]', loansPanel)
    const tbody = $('[data-loans]', loansPanel)
    const meta = $('[data-loans-meta]', loansPanel)
    const q = ($('[data-loans-search]', loansPanel)?.value || '').trim().toLowerCase()
    const isActive = state.loanView === 'active'
    const source = isActive ? state.activeLoans : state.returnedLoans
    const rows = q
      ? source.filter((l) => `${l.item_name} ${l.borrower_name} ${l.borrower_contact} ${l.notes}`.toLowerCase().includes(q))
      : source

    $$('[data-loan-view]', loansPanel).forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.loanView === state.loanView)))

    if (isActive) {
      head.innerHTML = '<tr><th>Item</th><th class="text-right whitespace-nowrap">Qty</th><th>Borrower</th><th class="whitespace-nowrap">Lent</th><th class="whitespace-nowrap">Due</th><th class="pr-0"><span class="sr-only">Action</span></th></tr>'
    } else {
      head.innerHTML = '<tr><th>Item</th><th class="text-right whitespace-nowrap">Qty</th><th>Borrower</th><th class="whitespace-nowrap">Lent</th><th class="whitespace-nowrap">Returned</th></tr>'
    }

    const cols = isActive ? 6 : 5
    meta.textContent = rows.length === source.length
      ? plural(source.length, isActive ? 'active loan' : 'returned loan')
      : `${count(rows.length)} of ${count(source.length)}`

    if (!rows.length) {
      tbody.innerHTML = emptyRow(cols, source.length ? 'No loans match that search.' : (isActive ? 'No hardware is currently out on loan.' : 'No returned loans yet.'))
      return
    }

    const today = CFG.today || ''
    tbody.innerHTML = rows.map((l) => {
      const notes = l.notes ? `<div class="mt-0.5 text-xs text-muted-foreground">${esc(l.notes)}</div>` : ''
      const contact = l.borrower_contact ? `<div class="mt-0.5 font-mono text-xs text-muted-foreground">${esc(l.borrower_contact)}</div>` : ''
      const lentCell = `<div class="whitespace-nowrap">${esc(fmtDate(l.lent_at))}</div><div class="text-xs text-muted-foreground">by ${esc(l.lent_by_name)}</div>`
      if (isActive) {
        const overdue = Boolean(l.due_date && today && l.due_date < today)
        const dueCell = l.due_date
          ? `<div class="whitespace-nowrap ${overdue ? 'font-medium text-destructive' : ''}">${esc(fmtYMD(l.due_date))}</div>${overdue ? '<div class="kicker text-destructive">Overdue</div>' : ''}`
          : '<span class="text-muted-foreground">—</span>'
        return `<tr>
          <td class="min-w-[12rem]"><div class="font-medium">${esc(l.item_name)}</div>${notes}</td>
          <td class="text-right font-mono tabular-nums">${count(l.quantity)}</td>
          <td class="min-w-[10rem]"><div class="font-medium">${esc(l.borrower_name)}</div>${contact}</td>
          <td>${lentCell}</td>
          <td>${dueCell}</td>
          <td class="pr-0 whitespace-nowrap text-right">
            <button type="button" class="btn btn-outline btn-sm" data-return-loan="${l.id}">Mark returned</button>
          </td>
        </tr>`
      }
      const returnedCell = `<div class="whitespace-nowrap">${esc(fmtDate(l.returned_at))}</div><div class="text-xs text-muted-foreground">by ${esc(l.returned_by_name)}</div>`
      return `<tr>
        <td class="min-w-[12rem]"><div class="font-medium">${esc(l.item_name)}</div>${notes}</td>
        <td class="text-right font-mono tabular-nums">${count(l.quantity)}</td>
        <td class="min-w-[10rem]"><div class="font-medium">${esc(l.borrower_name)}</div>${contact}</td>
        <td>${lentCell}</td>
        <td>${returnedCell}</td>
      </tr>`
    }).join('')
  }

  async function loadLoans(status) {
    if (!CAN_MANAGE) return
    try {
      const data = await api(`/api/web/inventory/loans?status=${encodeURIComponent(status)}`)
      const list = Array.isArray(data.loans) ? data.loans : []
      if (status === 'active') state.activeLoans = list
      else state.returnedLoans = list
      renderStats()
      if (state.tab === 'loans' && state.loanView === status) renderLoans()
    } catch (err) {
      if (loansPanel && state.tab === 'loans') {
        $('[data-loans]', loansPanel).innerHTML = emptyRow(state.loanView === 'active' ? 6 : 5, err.message)
      }
    }
  }

  if (loansPanel) {
    loansPanel.addEventListener('click', async (e) => {
      const btn = e.target.closest('button')
      if (!btn) return
      const d = btn.dataset
      if (d.action === 'loan-new') {
        openLoanDrawer(null)
      } else if (d.loanView) {
        state.loanView = d.loanView
        renderLoans()
        loadLoans(state.loanView)
      } else if (d.returnLoan) {
        await busy(loansPanel, async () => {
          try {
            await api(`/api/web/inventory/loans/${d.returnLoan}/return`, { method: 'POST' })
            toast('Marked returned')
            await Promise.all([loadItems(), loadLoans('active'), loadLoans('returned')])
          } catch (err) {
            toast(err.message)
          }
        })
      }
    })
    $('[data-loans-search]', loansPanel).addEventListener('input', () => renderLoans())
  }

  // ---- access panel (admins only) ----

  const accessPanel = $('[data-panel="access"]')

  function renderManagers() {
    if (!accessPanel) return
    const tbody = $('[data-managers]', accessPanel)
    const meta = $('[data-managers-meta]', accessPanel)
    meta.textContent = plural(state.managers.length, 'grant')

    const roleSelect = $('[data-role-options]', accessPanel)
    if (roleSelect) {
      const current = roleSelect.value
      const existingRoleIDs = new Set(state.managers.filter((m) => m.subject_type === 'role').map((m) => m.subject_id))
      const availableRoles = state.roles.filter((r) => !existingRoleIDs.has(r.id))
      roleSelect.innerHTML = availableRoles.length
        ? '<option value="">Choose a role…</option>' + availableRoles.map((r) => `<option value="${esc(r.id)}">@${esc(r.name)}</option>`).join('')
        : '<option value="">No remaining roles</option>'
      if ([...roleSelect.options].some((o) => o.value === current)) roleSelect.value = current
    }

    if (!state.managers.length) {
      tbody.innerHTML = emptyRow(4, 'No extra managers added yet. Only server admins can control inventory.')
      return
    }
    tbody.innerHTML = state.managers.map((m) => `<tr>
      <td><span class="kicker text-primary">${esc(m.subject_type === 'role' ? 'Role' : 'User')}</span></td>
      <td class="font-medium">${esc(m.name)}</td>
      <td class="font-mono text-xs text-muted-foreground">${esc(m.subject_id)}</td>
      <td class="pr-0 text-right">
        <button type="button" class="btn btn-outline btn-sm" data-remove-manager="${esc(m.subject_type)}:${esc(m.subject_id)}" data-confirm>Remove</button>
      </td>
    </tr>`).join('')
  }

  async function loadManagers() {
    if (!IS_ADMIN || !accessPanel) return
    try {
      const data = await api('/api/web/inventory/managers')
      state.managers = Array.isArray(data.managers) ? data.managers : []
      state.roles = Array.isArray(data.roles) ? data.roles : []
      renderManagers()
    } catch (err) {
      $('[data-managers]', accessPanel).innerHTML = emptyRow(4, err.message)
    }
  }

  if (accessPanel && IS_ADMIN) {
    const bindAddForm = (selector, subjectType) => {
      const form = $(selector, accessPanel)
      if (!form) return
      form.addEventListener('submit', async (e) => {
        e.preventDefault()
        const id = form.elements.subject_id.value.trim()
        const error = $('[data-form-error]', form)
        if (!id) {
          error.textContent = subjectType === 'role' ? 'Choose a role.' : 'Enter a Discord user ID.'
          return
        }
        error.textContent = ''
        await busy(form, async () => {
          try {
            await api('/api/web/inventory/managers', { method: 'POST', body: { subject_type: subjectType, subject_id: id } })
            form.reset()
            toast('Inventory access granted')
            await loadManagers()
          } catch (err) {
            error.textContent = err.message
          }
        })
      })
    }
    bindAddForm('[data-add-role-form]', 'role')
    bindAddForm('[data-add-user-form]', 'user')

    accessPanel.addEventListener('click', async (e) => {
      const btn = e.target.closest('[data-remove-manager]')
      if (!btn || !confirmed(btn)) return
      const [type, id] = btn.dataset.removeManager.split(':')
      await busy(accessPanel, async () => {
        try {
          await api(`/api/web/inventory/managers/${encodeURIComponent(type)}/${encodeURIComponent(id)}`, { method: 'DELETE' })
          toast('Access removed')
          await loadManagers()
        } catch (err) {
          toast(err.message)
        }
      })
    })
  }

  // ---- initial load ----

  if (tabs.length) {
    selectTab(location.hash.slice(1) || 'catalog', false)
  }
  loadItems()
  if (CAN_MANAGE) loadLoans('active')
})()
