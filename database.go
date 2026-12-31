package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"modernc.org/sqlite"
)

const (
	lockTimeout  = 5 * time.Second // wait for locks held by other programs
	countPerItem = 1 * time.Second // row count of one table
	countTotal   = 4 * time.Second // row counts of all tables together
	sizeLimit    = 2 * time.Second // dbstat reads the whole file
)

func init() {
	// SQLite's LIKE ignores case only for ASCII letters, so "ä" would not
	// find "Ä". This function compares with Unicode case rules.
	sqlite.MustRegisterDeterministicScalarFunction("sqliteditor_match", 2,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			if args[0] == nil {
				return int64(0), nil
			}
			if strings.Contains(strings.ToLower(plainText(args[0])), plainText(args[1])) {
				return int64(1), nil
			}
			return int64(0), nil
		})
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func qualified(ref tableRef) string { return "main." + quote(ref.Name) }

// ---------- opening and table overview ----------

// dataSource builds the file: URI. Only this form lets SQLite apply "mode":
// rw never creates a missing file, ro refuses every write.
func dataSource(path string, readonly bool) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/dir/file.db -> /C:/dir/file.db
	}
	q := url.Values{}
	q.Set("mode", "rw")
	if readonly {
		q.Set("mode", "ro")
		q.Set("_query_only", "1")
	}
	q.Set("_busy_timeout", fmt.Sprint(lockTimeout.Milliseconds()))
	q.Set("_foreign_keys", "1")
	q.Set("_defensive", "1")
	q.Set("_error_rc", "1")
	q.Set("_txlock", "immediate")
	u := url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}
	return u.String(), nil
}

const readonlyRollback = 776 // SQLITE_READONLY_ROLLBACK

func openDB(path string, readonly bool) (*sql.DB, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist", path)
	}
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	dsn, err := dataSource(path, readonly)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// The first read detects files that are not SQLite databases.
	var n int
	if err := db.QueryRow("SELECT count(*) FROM main.sqlite_schema").Scan(&n); err != nil {
		db.Close()
		// A database in WAL mode needs helper files next to it, even for
		// reading. Without write access to the folder that fails.
		var se *sqlite.Error
		if readonly && errors.As(err, &se) && se.Code() == readonlyRollback {
			return nil, fmt.Errorf("cannot read %s: a program was stopped in the middle of a change, which must be undone first; "+
				"open the file once without --readonly (%w)", path, err)
		}
		if readonly && errors.As(err, &se) && (se.Code()&0xff == 8 || se.Code()&0xff == 14) {
			return nil, fmt.Errorf("cannot read %s: it probably uses write-ahead logging (WAL), "+
				"and SQLite cannot create the -wal and -shm files in its folder; copy the file to a folder you can write to (%w)", path, err)
		}
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	return db, nil
}

func openFile(path string, readonly bool) tea.Cmd {
	return func() tea.Msg {
		db, err := openDB(path, readonly)
		if err != nil {
			return openedMsg{Err: err}
		}
		msg := overview(db, path)
		if msg.Err != nil {
			db.Close()
		}
		return msg
	}
}

func refreshTables(db *sql.DB, path string) tea.Cmd {
	return func() tea.Msg { return overview(db, path) }
}

func overview(db *sql.DB, path string) openedMsg {
	ctx := context.Background()
	msg := openedMsg{DB: db, DBName: filepath.Base(path)}

	var bytes int64
	err := db.QueryRowContext(ctx, `
		SELECT sqlite_version(), p.page_count * s.page_size
		FROM pragma_page_count AS p, pragma_page_size AS s
	`).Scan(&msg.Version, &bytes)
	if err != nil {
		return openedMsg{Err: err}
	}
	msg.DBSize = formatSize(bytes)

	msg.Tables, err = fetchTables(ctx, db)
	if err != nil {
		return openedMsg{Err: err}
	}
	fetchSizes(ctx, db, msg.Tables)

	all, cancel := context.WithTimeout(ctx, countTotal)
	defer cancel()
	for i := range msg.Tables {
		t := &msg.Tables[i]
		t.Rows = -1
		if t.child() {
			continue
		}
		one, cancelOne := context.WithTimeout(all, countPerItem)
		var n int64
		if db.QueryRowContext(one, "SELECT count(*) FROM "+qualified(*t)).Scan(&n) == nil {
			t.Rows = n
		}
		cancelOne()
	}
	return msg
}

// fetchTables lists tables, views and virtual tables without SQLite's
// internal sqlite_* tables, each followed by its indexes and triggers. The names come from sqlite_schema; table_list
// adds the kind and the WITHOUT ROWID flag.
func fetchTables(ctx context.Context, db *sql.DB) ([]tableRef, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT s.name, COALESCE(l.type, s.type), COALESCE(l.wr, 0)
		FROM main.sqlite_schema AS s
		LEFT JOIN pragma_table_list AS l ON l.schema = 'main' AND l.name = s.name
		WHERE s.type IN ('table', 'view') AND s.name NOT LIKE 'sqlite\_%' ESCAPE '\'
		ORDER BY s.name COLLATE NOCASE
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []tableRef
	for rows.Next() {
		var t tableRef
		if err := rows.Scan(&t.Name, &t.Kind, &t.WithoutRowid); err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // there is only one connection
	return addChildren(ctx, db, tables)
}

// fetchSizes fills in table sizes including indexes. dbstat reads every page
// of the file, so sizes stay empty when that takes too long.
func fetchSizes(ctx context.Context, db *sql.DB, tables []tableRef) {
	ctx, cancel := context.WithTimeout(ctx, sizeLimit)
	defer cancel()
	rows, err := db.QueryContext(ctx, `
		SELECT s.tbl_name, sum(d.pgsize)
		FROM (SELECT name, pgsize FROM dbstat WHERE aggregate = TRUE) AS d
		JOIN main.sqlite_schema AS s ON s.name = d.name AND s.type IN ('table', 'index')
		GROUP BY s.tbl_name COLLATE NOCASE
	`)
	if err != nil {
		return
	}
	defer rows.Close()
	sizes := map[string]int64{}
	for rows.Next() {
		var name string
		var n int64
		if rows.Scan(&name, &n) != nil {
			return
		}
		sizes[strings.ToLower(name)] = n
	}
	if rows.Err() != nil {
		return
	}
	for i := range tables {
		if n, ok := sizes[strings.ToLower(tables[i].Name)]; ok && !tables[i].child() {
			tables[i].Size = formatSize(n)
		}
	}
}

func formatSize(n int64) string {
	if n < 10*1024 {
		return fmt.Sprintf("%s bytes", groupInt(n))
	}
	f := float64(n)
	for _, unit := range []string{"kB", "MB", "GB"} {
		f /= 1024
		if f < 10*1024 {
			return fmt.Sprintf("%.0f %s", f, unit)
		}
	}
	return fmt.Sprintf("%.0f TB", f/1024)
}

// ---------- table data ----------

// fetchColumns returns the columns and the primary key, in key order.
func fetchColumns(ctx context.Context, db *sql.DB, ref tableRef) ([]colInfo, []string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name, type, dflt_value IS NOT NULL, pk, hidden
		FROM pragma_table_xinfo(?, 'main') ORDER BY cid
	`, ref.Name)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var cols []colInfo
	pkAt := map[int]int{} // position in the key -> column index
	for rows.Next() {
		var c colInfo
		var pk, hidden int
		if err := rows.Scan(&c.Name, &c.Type, &c.Auto, &pk, &hidden); err != nil {
			return nil, nil, err
		}
		if hidden == 1 {
			continue // hidden column of a virtual table
		}
		c.ReadOnly = hidden == 2 || hidden == 3 // generated: virtual, stored
		if pk > 0 {
			pkAt[pk] = len(cols)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var pk []string
	for i := 1; i <= len(pkAt); i++ {
		pk = append(pk, cols[pkAt[i]].Name)
	}
	// A single INTEGER PRIMARY KEY is the rowid and is assigned by SQLite.
	if len(pk) == 1 && !ref.WithoutRowid && strings.EqualFold(cols[pkAt[1]].Type, "INTEGER") {
		cols[pkAt[1]].Auto = true
	}
	return cols, pk, nil
}

// rowidName returns a name for the rowid that no column hides, or "" when
// there is no usable rowid.
func rowidName(ref tableRef, cols []colInfo) string {
	if ref.WithoutRowid || (ref.Kind != kindTable && ref.Kind != kindShadow) {
		return ""
	}
next:
	for _, name := range []string{"rowid", "_rowid_", "oid"} {
		for _, c := range cols {
			if strings.EqualFold(c.Name, name) {
				continue next
			}
		}
		return name
	}
	return ""
}

// searchClause returns the WHERE of a page or an export, or "".
func searchClause(cols []colInfo, search string) (string, []any) {
	if search == "" {
		return "", nil
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		q := "t." + quote(c.Name)
		parts[i] = fmt.Sprintf("CASE typeof(%s) WHEN 'blob' THEN 0 ELSE sqliteditor_match(%s, ?1) END", q, q)
	}
	return " WHERE " + strings.Join(parts, " OR "), []any{strings.ToLower(search)}
}

// orderClause returns the ORDER BY of a page or an export, or "".
func orderClause(ref tableRef, cols []colInfo, pk []string, sort sortOrder) string {
	var order []string
	// The key and the rowid keep equal values in a fixed order. They stay
	// ascending after a descending sort: on a large table with many equal
	// values the opposite direction is several times slower.
	if s := sort.orderBy(); s != "" {
		order = append(order, s)
	}
	for _, c := range pk {
		if c != sort.Column {
			order = append(order, "t."+quote(c))
		}
	}
	if rowid := rowidName(ref, cols); rowid != "" {
		order = append(order, "t."+rowid) // also makes NULL keys stable
	}
	if len(order) == 0 {
		return ""
	}
	return " ORDER BY " + strings.Join(order, ", ")
}

func loadTable(db *sql.DB, ref tableRef, page int, search string, sort sortOrder) tea.Cmd {
	return func() tea.Msg { return readPage(context.Background(), db, ref, page, search, sort) }
}

func readPage(ctx context.Context, db *sql.DB, ref tableRef, page int, search string, sort sortOrder) tableLoadedMsg {
	fail := func(err error) tableLoadedMsg { return tableLoadedMsg{Ref: ref, Err: err} }

	cols, pk, err := fetchColumns(ctx, db, ref)
	if err != nil {
		return fail(err)
	}
	if len(cols) == 0 {
		return fail(fmt.Errorf("cannot read the columns of %s", ref.Name))
	}
	sort = sort.checked(cols)

	where, args := searchClause(cols, search)

	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+qualified(ref)+" AS t"+where, args...).Scan(&total); err != nil {
		return fail(err)
	}
	lastPage := 0
	if total > 0 {
		lastPage = int((total - 1) / pageSize)
	}
	page = clamp(page, 0, lastPage)

	// Three expressions per column: storage class, value, blob length. The
	// CASE also removes the declared type from the result; otherwise the
	// driver would turn DATE and DATETIME text into time values.
	var sel []string
	rowid := rowidName(ref, cols)
	if rowid != "" {
		sel = append(sel, "t."+rowid)
	} else {
		sel = append(sel, "NULL")
	}
	for _, c := range cols {
		q := "t." + quote(c.Name)
		blob := fmt.Sprintf("substr(%s, 1, %d)", q, blobHeadBytes)
		if contains(pk, c.Name) {
			blob = q // needed in full to find the row again
		}
		sel = append(sel,
			"typeof("+q+")",
			fmt.Sprintf("CASE typeof(%s) WHEN 'blob' THEN %s ELSE %s END", q, blob, q),
			fmt.Sprintf("CASE typeof(%s) WHEN 'blob' THEN length(%s) ELSE 0 END", q, q))
	}
	query := "SELECT " + strings.Join(sel, ", ") + " FROM " + qualified(ref) + " AS t" + where + orderClause(ref, cols, pk, sort)
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", pageSize, page*pageSize)

	rs, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return fail(err)
	}
	defer rs.Close()

	var result []row
	for rs.Next() {
		var id sql.NullInt64
		cells := make([]cell, len(cols))
		ptrs := []any{&id}
		for i := range cells {
			ptrs = append(ptrs, &cells[i].Class, &cells[i].Raw, &cells[i].BlobLen)
		}
		if err := rs.Scan(ptrs...); err != nil {
			return fail(err)
		}
		for i := range cells {
			if !cells[i].blob() {
				continue
			}
			b, _ := cells[i].Raw.([]byte)
			cells[i].BlobHead = fmt.Sprintf("%X", b[:minInt(len(b), blobHeadBytes)])
			if !contains(pk, cols[i].Name) {
				cells[i].Raw = nil
			} else if b == nil {
				cells[i].Raw = []byte{}
			}
		}
		result = append(result, row{HasRowid: id.Valid, Rowid: id.Int64, Cells: cells})
	}
	if err := rs.Err(); err != nil {
		return fail(err)
	}

	for i := range cols {
		seen, numeric := false, true
		for _, r := range result {
			if !r.Cells[i].null() {
				seen = true
				numeric = numeric && r.Cells[i].number()
			}
		}
		cols[i].Numeric = seen && numeric
	}
	return tableLoadedMsg{Ref: ref, Cols: cols, PK: pk, Rows: result, Page: page, Search: search, Sort: sort, Total: int(total)}
}

// ---------- changes ----------

var errRowChanged = errors.New("the row no longer has the values shown here, or a trigger refused the change; nothing was saved. Close this dialog and press r to reload")

// matchRow builds a WHERE clause that finds exactly the row on screen.
//
// The rowid (or the primary key of a WITHOUT ROWID table) finds the row
// quickly. All values are compared as well: another program may have changed
// the row, and VACUUM can give a rowid to a different row.
func matchRow(ref tableRef, cols []colInfo, pk []string, r row) (string, []any) {
	var parts []string
	var args []any
	if r.HasRowid {
		parts = append(parts, rowidName(ref, cols)+" = ?")
		args = append(args, r.Rowid)
	}
	for i, c := range cols {
		q, v := quote(c.Name), r.Cells[i]
		if !r.HasRowid && contains(pk, c.Name) && v.Raw != nil {
			parts = append(parts, q+" = ?") // can use the key's index
			args = append(args, v.Raw)
		}
		parts = append(parts, "typeof("+q+") = ?")
		args = append(args, v.Class)
		switch {
		case v.null():
		case v.blob():
			parts = append(parts, "length("+q+") = ?", fmt.Sprintf("hex(substr(%s, 1, %d)) = ?", q, blobHeadBytes))
			args = append(args, v.BlobLen, v.BlobHead)
		default:
			// BINARY: a NOCASE column would accept "ABC" for "abc".
			parts = append(parts, q+" COLLATE BINARY = ?")
			args = append(args, v.Raw)
		}
	}
	return strings.Join(parts, " AND "), args
}

// changeOne runs a statement ending in RETURNING and commits it only if it
// affected exactly one row. It returns the single returned value.
func changeOne(db *sql.DB, query string, args []any) (string, error) {
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	rs, err := tx.Query(query, args...)
	if err != nil {
		return "", err
	}
	n, result := 0, ""
	for rs.Next() {
		n++
		if err := rs.Scan(&result); err != nil {
			rs.Close()
			return "", err
		}
	}
	err = rs.Err()
	rs.Close()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", errRowChanged
	}
	return result, tx.Commit()
}

func updateCell(db *sql.DB, ref tableRef, cols []colInfo, pk []string, r row, col int, value any) tea.Cmd {
	return func() tea.Msg {
		where, args := matchRow(ref, cols, pk, r)
		q := quote(cols[col].Name)
		class, err := changeOne(db,
			fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s RETURNING typeof(%s)", qualified(ref), q, where, q),
			append([]any{value}, args...))
		if err != nil {
			return opDoneMsg{Err: err}
		}
		info := "Cell updated."
		if old := r.Cells[col].Class; old != "null" && class != "null" && class != old {
			info = fmt.Sprintf("Cell updated; its type changed from %s to %s.", old, class)
		}
		return opDoneMsg{Info: info}
	}
}

func deleteRow(db *sql.DB, ref tableRef, cols []colInfo, pk []string, r row) tea.Cmd {
	return func() tea.Msg {
		where, args := matchRow(ref, cols, pk, r)
		if _, err := changeOne(db, fmt.Sprintf("DELETE FROM %s WHERE %s RETURNING ''", qualified(ref), where), args); err != nil {
			return opDoneMsg{Err: err}
		}
		return opDoneMsg{Info: "Row deleted."}
	}
}

func insertRow(db *sql.DB, ref tableRef, names []string, values []any) tea.Cmd {
	return func() tea.Msg {
		query := "INSERT INTO " + qualified(ref)
		if len(names) == 0 {
			query += " DEFAULT VALUES"
		} else {
			quoted := make([]string, len(names))
			for i, n := range names {
				quoted[i] = quote(n)
			}
			query += fmt.Sprintf(" (%s) VALUES (?%s)", strings.Join(quoted, ", "), strings.Repeat(", ?", len(names)-1))
		}
		if _, err := changeOne(db, query+" RETURNING ''", values); err != nil {
			if errors.Is(err, errRowChanged) {
				err = errors.New("a trigger refused the new row; nothing was saved")
			}
			return opDoneMsg{Err: err}
		}
		return opDoneMsg{Info: "Row inserted."}
	}
}
