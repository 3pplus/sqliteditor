package main

// Creating, replacing and deleting indexes, views and triggers.
//
// SQLite accepts many statements that cannot work, such as a trigger on a
// missing column. So a change runs in a transaction, is checked there, and is
// committed only if nothing is broken by it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"modernc.org/sqlite"
)

// schemaChange describes one change of an index, view or trigger.
type schemaChange struct {
	Kind string        // kindIndex, kindView or kindTrigger
	SQL  string        // the CREATE statement; empty: delete Old
	Old  *schemaObject // object to replace or delete; nil when creating
}

// schemaDoneMsg reports the result; handleSchemaDone in objects.go takes it.
type schemaDoneMsg struct {
	Change schemaChange
	Ref    tableRef // the new object, unless it was deleted
	Err    error
}

func changeSchema(ctx context.Context, db *sql.DB, c schemaChange) tea.Cmd {
	return func() tea.Msg {
		ref, err := runSchemaChange(ctx, db, c)
		return schemaDoneMsg{Change: c, Ref: ref, Err: err}
	}
}

// runSchemaChange makes one change and commits it only if every check passes.
func runSchemaChange(ctx context.Context, db *sql.DB, c schemaChange) (tableRef, error) {
	stmt, err := c.check()
	if err != nil {
		return tableRef{}, err
	}
	tx, end, err := beginChange(ctx, db)
	if err != nil {
		return tableRef{}, err
	}
	defer end()
	ref, err := applyChange(ctx, tx, c, stmt)
	if ctx.Err() != nil {
		return tableRef{}, ctx.Err()
	}
	if err != nil {
		return tableRef{}, err
	}
	// The commit does not watch ctx: its result is the truth.
	if err := tx.Commit(); err != nil {
		return tableRef{}, err
	}
	return ref, nil
}

// check looks at the statement before anything runs.
func (c schemaChange) check() (createStmt, error) {
	if c.SQL == "" && c.Old != nil {
		return createStmt{}, nil
	}
	return checkCreate(c.Kind, c.SQL)
}

// beginChange starts a transaction. ctx can end the wait for a lock, but not
// the transaction itself, so that only the caller commits or rolls back.
func beginChange(ctx context.Context, db *sql.DB) (*sql.Tx, func(), error) {
	own, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	tx, err := db.BeginTx(own, nil)
	if !stop() { // ctx is done
		if err == nil {
			tx.Rollback()
		}
		cancel()
		return nil, nil, ctx.Err()
	}
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return tx, func() { tx.Rollback(); cancel() }, nil
}

// applyChange runs the change and all checks inside the transaction. After an
// error the caller must roll back at once: SQLite may have ended the
// transaction itself, and another statement would then be permanent.
func applyChange(ctx context.Context, tx *sql.Tx, c schemaChange, stmt createStmt) (tableRef, error) {
	fail := func(err error) (tableRef, error) { return tableRef{}, err }
	before, err := readSchema(ctx, tx)
	if err != nil {
		return fail(err)
	}
	var writes map[string]string
	var triggers []namedSQL
	if c.Old != nil {
		if triggers, err = checkUnchanged(ctx, tx, *c.Old); err != nil {
			return fail(err)
		}
		if writes, err = testWrites(ctx, tx); err != nil {
			return fail(err)
		}
		if _, err := tx.ExecContext(ctx, "DROP "+c.Kind+" "+qualified(c.Old.Ref)); err != nil {
			return fail(err)
		}
	}
	if c.SQL != "" {
		if _, err := tx.ExecContext(ctx, stmt.SQL); err != nil {
			return fail(explainDuplicates(ctx, tx, stmt, err))
		}
		if err := recreateTriggers(ctx, tx, triggers); err != nil {
			return fail(err)
		}
	}
	after, err := readSchema(ctx, tx)
	if err != nil {
		return fail(err)
	}
	ref, err := changedObject(before, after, c)
	if err != nil {
		return fail(err)
	}
	if c.SQL != "" {
		if err := checkNew(ctx, tx, &ref, stmt); err != nil {
			return fail(err)
		}
	}
	if c.Old != nil {
		if err := compareWrites(ctx, tx, writes); err != nil {
			return fail(err)
		}
	}
	return ref, nil
}

type namedSQL struct{ Name, SQL string }

// checkUnchanged refuses if the object is no longer what the user saw. It
// returns the triggers of a view, which DROP VIEW deletes.
func checkUnchanged(ctx context.Context, tx *sql.Tx, old schemaObject) ([]namedSQL, error) {
	now, err := readObject(ctx, tx, old.Ref)
	if err != nil {
		return nil, err
	}
	if now.SQL != old.SQL || !slices.Equal(now.Triggers, old.Triggers) {
		return nil, fmt.Errorf("the %s %s was changed by another program; nothing was changed. Close this dialog and try again",
			old.Ref.Kind, old.Ref.Name)
	}
	var triggers []namedSQL
	for _, name := range now.Triggers {
		t := namedSQL{Name: name}
		if err := tx.QueryRowContext(ctx, "SELECT sql FROM main.sqlite_schema WHERE type = 'trigger' AND name = ?", name).
			Scan(&t.SQL); err != nil {
			return nil, err
		}
		triggers = append(triggers, t)
	}
	return triggers, nil
}

func recreateTriggers(ctx context.Context, tx *sql.Tx, triggers []namedSQL) error {
	for _, t := range triggers {
		stmt, err := checkCreate(kindTrigger, t.SQL) // a damaged file can contain anything
		if err == nil {
			_, err = tx.ExecContext(ctx, stmt.SQL)
		}
		if err != nil {
			return fmt.Errorf("the trigger %s of this view cannot be kept: %w; delete the trigger first, or keep the view's name", t.Name, err)
		}
	}
	return nil
}

// changedObject compares the schema before and after the change and returns
// the new object. Any difference beyond the intended one is an error.
func changedObject(before, after schemaState, c schemaChange) (tableRef, error) {
	other := fmt.Errorf("the statement changed more than one %s; nothing was changed", c.Kind)
	if before.Settings != after.Settings {
		return tableRef{}, other
	}
	// Root pages are left out: with auto_vacuum, deleting an index moves
	// those of other tables.
	diff := map[schemaRow]int{}
	for r, n := range after.Rows {
		r.Root = 0
		diff[r] += n
	}
	for r, n := range before.Rows {
		r.Root = 0
		diff[r] -= n
		if c.Old == nil {
			continue
		}
		name := c.Old.Ref.Name
		isOld := r.Type == c.Kind && r.Name == name
		lost := c.SQL == "" && c.Kind == kindView && r.Type == kindTrigger && asciiLower(r.Table) == asciiLower(name)
		if isOld || lost {
			diff[r] += n
		}
	}
	ref := tableRef{Kind: c.Kind, Rows: -1}
	for r, n := range diff {
		switch {
		case n == 0:
		case n == 1 && c.SQL != "" && ref.Name == "" && r.Type == c.Kind && r.SQL.Valid:
			ref.Name, ref.Parent = r.Name, r.Table
		default:
			return tableRef{}, other
		}
	}
	if c.SQL == "" {
		return tableRef{}, nil
	}
	if ref.Name == "" { // IF NOT EXISTS
		return tableRef{}, fmt.Errorf("this name is already in use; no %s was created", c.Kind)
	}
	return ref, nil
}

// checkNew finds what SQLite accepts although it cannot work, and completes
// ref.
func checkNew(ctx context.Context, tx *sql.Tx, ref *tableRef, stmt createStmt) error {
	if ref.Kind == kindView {
		ref.Parent = ""
		if err := compile(ctx, tx, "SELECT * FROM "+qualified(*ref)); err != nil {
			return fmt.Errorf("the view cannot be read: %w", err)
		}
		return nil
	}
	// A trigger is stored with the table name as written in its text.
	if err := tx.QueryRowContext(ctx, `SELECT name FROM main.sqlite_schema
		WHERE type IN ('table', 'view') AND name = ? COLLATE NOCASE`, ref.Parent).Scan(&ref.Parent); err != nil {
		return err
	}
	if ref.Kind == kindTrigger {
		return checkTrigger(ctx, tx, *ref, stmt)
	}
	return checkIndexNames(ctx, tx, *ref, stmt)
}

// compile lets SQLite translate a statement without running it.
func compile(ctx context.Context, tx *sql.Tx, query string) error {
	_, err := tx.ExecContext(ctx, "EXPLAIN "+query)
	return err
}

type tableColumn struct {
	Name      string
	Generated bool
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]tableColumn, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name, hidden IN (2, 3) FROM pragma_table_xinfo(?, 'main') ORDER BY cid", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []tableColumn
	for rows.Next() {
		var c tableColumn
		if err := rows.Scan(&c.Name, &c.Generated); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// ---------- indexes ----------

// checkIndexNames refuses "typo". SQLite takes a name in double quotes that is
// not a column for a text, and the index would hold the same text for every
// row, or in a WHERE none at all.
func checkIndexNames(ctx context.Context, tx *sql.Tx, ref tableRef, stmt createStmt) error {
	cols, err := tableColumns(ctx, tx, ref.Parent)
	if err != nil {
		return err
	}
	known := map[string]bool{"rowid": true, "_rowid_": true, "oid": true}
	for _, c := range cols {
		known[asciiLower(c.Name)] = true
	}
	for i := 2; i < len(stmt.Rest); i++ { // 0 and 1 are ON and the table
		t, prev, next := stmt.at(i), stmt.at(i-1), stmt.at(i+1)
		name := unquote(t.Text)
		switch {
		case t.Text[0] != '"', known[asciiLower(name)]:
		case prev.is("COLLATE"), prev.is("AS"), next.Text == "(", next.Text == ".":
			// a collation, a type, a function or the table
		default:
			return fmt.Errorf("%s has no column %s; if it is meant as text, write it in single quotes", ref.Parent, t.Text)
		}
	}
	return nil
}

const (
	duplicateLimit = 2 * time.Second // for finding examples
	duplicateCount = 3
	uniqueFailed   = 2067 // SQLITE_CONSTRAINT_UNIQUE
)

// explainDuplicates adds examples to the error of a UNIQUE index, which
// itself names only the columns.
func explainDuplicates(ctx context.Context, tx *sql.Tx, stmt createStmt, failed error) error {
	var se *sqlite.Error
	if !errors.As(failed, &se) || se.Code() != uniqueFailed {
		return failed
	}
	ctx, cancel := context.WithTimeout(ctx, duplicateLimit)
	defer cancel()
	list, err := findDuplicates(ctx, tx, stmt)
	if err != nil || len(list) == 0 {
		return failed
	}
	if len(list) > duplicateCount {
		list = append(list[:duplicateCount], "and more")
	}
	return errors.New("the rows are not unique: " + strings.Join(list, ", "))
}

func findDuplicates(ctx context.Context, tx *sql.Tx, stmt createStmt) ([]string, error) {
	table, terms, where := stmt.indexParts()
	conds := []string{"1"}
	if where != "" {
		conds = append(conds, "("+where+")")
	}
	sel := []string{"count(*)"}
	for _, t := range terms {
		sel = append(sel, cellColumns("("+t+")"))
		conds = append(conds, "("+t+") IS NOT NULL") // NULLs are never equal
	}
	// The expressions bring their collations with them.
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s GROUP BY %s HAVING count(*) > 1 LIMIT %d",
		strings.Join(sel, ", "), qualified(tableRef{Name: table}), strings.Join(conds, " AND "),
		strings.Join(terms, ", "), duplicateCount+1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var n int64
		cells, err := scanCells(rows, len(terms), &n)
		if err != nil {
			return nil, err
		}
		values := make([]string, len(cells))
		for i, c := range cells {
			values[i] = ansi.Truncate(clean(c.text()), 24, gl.Ellipsis)
			if c.Class == "text" {
				values[i] = "'" + values[i] + "'"
			}
		}
		text := ansi.Truncate(strings.Join(values, " + "), 60, gl.Ellipsis)
		list = append(list, fmt.Sprintf("%s (%s times)", text, groupInt(n)))
	}
	return list, rows.Err()
}

// cellColumns is the SQL for one cell, as in readPage: storage class, value
// and BLOB length, without the declared type.
func cellColumns(q string) string {
	return fmt.Sprintf("typeof(%[1]s), CASE typeof(%[1]s) WHEN 'blob' THEN substr(%[1]s, 1, %[2]d) ELSE %[1]s END, "+
		"CASE typeof(%[1]s) WHEN 'blob' THEN length(%[1]s) ELSE 0 END", q, blobHeadBytes)
}

// scanCells reads the columns in first and then n cells.
func scanCells(rows *sql.Rows, n int, first ...any) ([]cell, error) {
	cells := make([]cell, n)
	for i := range cells {
		first = append(first, &cells[i].Class, &cells[i].Raw, &cells[i].BlobLen)
	}
	if err := rows.Scan(first...); err != nil {
		return nil, err
	}
	for i := range cells {
		if b, ok := cells[i].Raw.([]byte); ok && cells[i].blob() {
			cells[i].BlobHead = fmt.Sprintf("%X", b)
		}
	}
	return cells, nil
}

// ---------- triggers and writes ----------

// triggerWrite returns a statement that would run the trigger.
func triggerWrite(ctx context.Context, tx *sql.Tx, stmt createStmt) (triggerHead, string, error) {
	h, err := stmt.triggerHead()
	if err != nil {
		return h, "", err
	}
	table := qualified(tableRef{Name: h.Table})
	switch h.Event {
	case "INSERT":
		return h, "INSERT INTO " + table + " DEFAULT VALUES", nil
	case "DELETE":
		return h, "DELETE FROM " + table, nil
	}
	cols, err := tableColumns(ctx, tx, h.Table)
	if err != nil {
		return h, "", err
	}
	known := map[string]tableColumn{}
	names := h.Of
	for _, c := range cols {
		known[asciiLower(c.Name)] = c
		if len(h.Of) == 0 {
			names = append(names, c.Name)
		}
	}
	hasRowid := false
	if err := tx.QueryRowContext(ctx, `SELECT type = 'table' AND NOT wr FROM pragma_table_list
		WHERE schema = 'main' AND name = ? COLLATE NOCASE`, h.Table).Scan(&hasRowid); err != nil {
		return h, "", err
	}
	set := ""
	for _, name := range names {
		c, ok := known[asciiLower(name)]
		if !ok && hasRowid && contains([]string{"rowid", "_rowid_", "oid"}, asciiLower(name)) {
			c, ok = tableColumn{Name: name}, true
		}
		if !ok {
			// SQLite ignores the name, and the trigger would not run.
			return h, "", fmt.Errorf("%s in UPDATE OF is not a column of %s", name, h.Table)
		}
		if set == "" && !c.Generated {
			set = quote(c.Name)
		}
	}
	if set == "" {
		return h, "", errors.New("the trigger would never run: a generated column cannot be updated directly; name the columns it is computed from")
	}
	return h, "UPDATE " + table + " SET " + set + " = " + set, nil
}

// checkTrigger compiles a write that runs the new trigger. SQLite accepts a
// trigger that refers to missing tables or columns, and then refuses every
// such write.
func checkTrigger(ctx context.Context, tx *sql.Tx, ref tableRef, stmt createStmt) error {
	head, write, err := triggerWrite(ctx, tx, stmt)
	if err != nil {
		return err
	}
	refuse := func(err error) error {
		return fmt.Errorf("with this trigger every %s on %s would fail: %w", head.Event, ref.Parent, err)
	}
	failed := compile(ctx, tx, write)
	if failed == nil {
		return nil
	}

	// Something else may be broken already, which is no reason to refuse.
	var others []string
	rows, err := tx.QueryContext(ctx, `SELECT name FROM main.sqlite_schema
		WHERE type = 'trigger' AND tbl_name = ? COLLATE NOCASE AND name <> ?`, ref.Parent, ref.Name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		others = append(others, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	without, err := compileWithout(ctx, tx, write, ref.Name)
	switch {
	case err != nil:
		return err
	case without == nil:
		return refuse(failed)
	}
	alone, err := compileWithout(ctx, tx, write, others...)
	if err != nil || alone == nil {
		return err
	}
	none, err := compileWithout(ctx, tx, write, append(others, ref.Name)...)
	switch {
	case err != nil:
		return err
	case none != nil && none.Error() == alone.Error():
		return nil // the table itself is at fault
	}
	return refuse(alone)
}

// compileWithout compiles a statement as if these triggers did not exist.
func compileWithout(ctx context.Context, tx *sql.Tx, query string, triggers ...string) (result, err error) {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT sqliteditor_check"); err != nil {
		return nil, err
	}
	for _, name := range triggers {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER "+qualified(tableRef{Name: name})); err != nil {
			return nil, err
		}
	}
	result = compile(ctx, tx, query)
	for _, q := range []string{"ROLLBACK TO sqliteditor_check", "RELEASE sqliteditor_check"} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return nil, err
		}
	}
	return result, ctx.Err()
}

// testWrites compiles the writes that a removed or changed object could break
// and returns the error text of each, empty if it works. These are the writes
// that run triggers, which may use a view, an index (upsert, INDEXED BY) or
// each other, and those that check a foreign key, which needs a UNIQUE index.
func testWrites(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	pairs := func(query string) (list []namedSQL, err error) {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var p namedSQL
			if err := rows.Scan(&p.Name, &p.SQL); err != nil {
				return nil, err
			}
			list = append(list, p)
		}
		return list, rows.Err()
	}
	result := map[string]string{}
	test := func(what, query string, err error) {
		if _, done := result[what]; done {
			return // many foreign keys can refer to one table
		}
		if err == nil {
			err = compile(ctx, tx, query)
		}
		result[what] = ""
		if err != nil {
			result[what] = err.Error()
		}
	}

	triggers, err := pairs("SELECT name, sql FROM main.sqlite_schema WHERE type = 'trigger'")
	if err != nil {
		return nil, err
	}
	for _, t := range triggers {
		query := ""
		stmt, err := checkCreate(kindTrigger, t.SQL)
		if err == nil {
			_, query, err = triggerWrite(ctx, tx, stmt)
		}
		test("the trigger "+t.Name, query, err)
	}
	keys, err := pairs(`SELECT DISTINCT s.name, f."table" FROM main.sqlite_schema AS s
		JOIN pragma_foreign_key_list(s.name, 'main') AS f WHERE s.type = 'table'`)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		test("every INSERT on "+k.Name, "INSERT INTO "+qualified(tableRef{Name: k.Name})+" DEFAULT VALUES", nil)
		test("every DELETE on "+k.SQL, "DELETE FROM "+qualified(tableRef{Name: k.SQL}), nil)
	}
	return result, ctx.Err()
}

// compareWrites refuses if something that worked before does not any more.
func compareWrites(ctx context.Context, tx *sql.Tx, before map[string]string) error {
	after, err := testWrites(ctx, tx)
	if err != nil {
		return err
	}
	for _, what := range slices.Sorted(maps.Keys(after)) {
		if old, known := before[what]; known && old == "" && after[what] != "" {
			return fmt.Errorf("%s would fail after this change: %s", what, after[what])
		}
	}
	return nil
}

// ---------- preview ----------

// viewPreview is the first rows of a view, as text that is safe to draw.
type viewPreview struct {
	Cols []string
	Rows [][]string
	More bool // there are more rows than these
}

// previewMsg carries a viewPreview; it arrives through forwardSQL.
type previewMsg struct {
	Preview viewPreview
	Err     error
}

func fetchPreview(ctx context.Context, db *sql.DB, text string, old *schemaObject) tea.Cmd {
	return func() tea.Msg {
		p, err := runPreview(ctx, db, text, old)
		return previewMsg{Preview: p, Err: err}
	}
}

const (
	previewRows  = 20
	previewLimit = 3 * time.Second
)

// runPreview creates the view, reads its first rows and rolls back.
func runPreview(ctx context.Context, db *sql.DB, text string, old *schemaObject) (viewPreview, error) {
	fail := func(err error) (viewPreview, error) { return viewPreview{}, err }
	c := schemaChange{Kind: kindView, SQL: text, Old: old}
	stmt, err := checkCreate(kindView, text)
	if err != nil {
		return fail(err)
	}
	tx, end, err := beginChange(ctx, db)
	if err != nil {
		return fail(err)
	}
	defer end()
	limited, cancel := context.WithTimeout(ctx, previewLimit) // without the wait for a lock
	defer cancel()
	ref, err := applyChange(limited, tx, c, stmt)
	var p viewPreview
	if err == nil {
		p, err = readPreview(limited, tx, ref)
	}
	switch {
	case ctx.Err() != nil:
		return fail(ctx.Err())
	case limited.Err() != nil:
		return fail(fmt.Errorf("no preview: the first %d rows took longer than %d seconds; the view can be saved all the same",
			previewRows, int(previewLimit.Seconds())))
	case err != nil:
		return fail(err)
	}
	return p, nil
}

func readPreview(ctx context.Context, tx *sql.Tx, ref tableRef) (viewPreview, error) {
	var p viewPreview
	cols, err := tableColumns(ctx, tx, ref.Name)
	if err != nil {
		return p, err
	}
	sel := make([]string, len(cols))
	for i, c := range cols {
		p.Cols = append(p.Cols, clean(c.Name))
		sel[i] = cellColumns("p." + quote(c.Name))
	}
	// MATERIALIZED: the view is computed once, not for each expression.
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("WITH p AS MATERIALIZED (SELECT * FROM %s LIMIT %d) SELECT %s FROM p",
		qualified(ref), previewRows+1, strings.Join(sel, ", ")))
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(p.Rows) == previewRows {
			p.More = true
			break
		}
		cells, err := scanCells(rows, len(cols))
		if err != nil {
			return p, err
		}
		line := make([]string, len(cells))
		for i, c := range cells {
			line[i] = clean(c.text())
		}
		p.Rows = append(p.Rows, line)
	}
	return p, rows.Err()
}
