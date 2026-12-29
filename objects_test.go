package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

const objectSchema = `
CREATE TABLE orders(id INTEGER PRIMARY KEY, customer TEXT, total REAL);
CREATE TABLE customers(id INTEGER PRIMARY KEY, name TEXT UNIQUE);
CREATE TABLE audit(note TEXT);
INSERT INTO orders VALUES(1, 'ann', 5), (2, 'bob', 7);
CREATE INDEX orders_customer ON Orders(customer);
CREATE TRIGGER orders_after AFTER UPDATE ON orders BEGIN INSERT INTO audit VALUES(OLD.id); END;
CREATE TRIGGER customers AFTER DELETE ON orders BEGIN SELECT 1; END;
CREATE VIEW big AS SELECT * FROM orders WHERE total > 6;
CREATE TRIGGER big_ins INSTEAD OF INSERT ON big BEGIN INSERT INTO orders VALUES(NEW.id, NEW.customer, NEW.total); END;`

// objectModel is a model with the list loaded from a file with objectSchema.
func objectModel(t *testing.T, ro bool) model {
	t.Helper()
	path := t.TempDir() + "/o.db"
	db := newDB(t, path)
	mustExec(t, db, objectSchema)
	db.Close()
	return newTableModel(t, path, ro, 110, 30)
}

func listText(m model) string {
	var out []string
	for _, i := range m.visibleTables() {
		out = append(out, m.tables[i].tag()+m.tables[i].Name)
	}
	return strings.Join(out, ",")
}

func onEntry(t *testing.T, m model, kind, name string) model {
	t.Helper()
	for i, ti := range m.visibleTables() {
		if m.tables[ti].Kind == kind && m.tables[ti].Name == name {
			m.focus, m.tableCursor = focusTables, i
			return m
		}
	}
	t.Fatalf("no %s %s in %s", kind, name, listText(m))
	return m
}

const objectList = "audit, vwbig,tr big_ins,customers,orders,ix orders_customer,tr customers,tr orders_after"

func TestObjectList(t *testing.T) {
	m := objectModel(t, false)
	if got := listText(m); got != objectList {
		t.Fatalf("list: %s", got)
	}
	// The trigger "customers" and the table "customers" are two entries.
	m = pressRun(t, onEntry(t, m, kindTrigger, "customers"), "r")
	if ref, _ := m.cursorTable(); ref.Kind != kindTrigger {
		t.Fatalf("cursor after refresh on %+v", ref)
	}
	m = pressRun(t, m, "enter")
	if m.dialog != dlgDDL || !strings.Contains(m.ddlText(), "AFTER DELETE") || strings.Contains(m.ddlText(), "CREATE TABLE") {
		t.Fatalf("DDL of the trigger:\n%s", m.ddlText())
	}
	m = pressRun(t, m, "d", "o")
	if got := listText(m); got != "audit, vwbig,customers,orders" {
		t.Fatalf("hidden: %s", got)
	}
	if ref, _ := m.cursorTable(); ref.Name != "orders" {
		t.Fatalf("cursor after hiding on %+v", ref)
	}
	for _, l := range strings.Split(m.View(), "\n") {
		if width(l) != m.width {
			t.Fatalf("line of %d cells: %s", width(l), l)
		}
	}
}

func TestPutObject(t *testing.T) {
	path := t.TempDir() + "/o.db"
	db := newDB(t, path)
	mustExec(t, db, objectSchema)
	list, err := fetchTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) *tableRef {
		for _, x := range list {
			if x.Name == name {
				return &x
			}
		}
		t.Fatal(name)
		return nil
	}
	for _, c := range []struct {
		old, ref *tableRef
		want     string
	}{
		{nil, &tableRef{Name: "Audit2"}, "audit,Audit2,big,big_ins,customers,orders,orders_customer,customers,orders_after"},
		{nil, &tableRef{Name: "zz"}, "audit,big,big_ins,customers,orders,orders_customer,customers,orders_after,zz"},
		{nil, &tableRef{Name: "a", Kind: kindIndex, Parent: "orders"}, "audit,big,big_ins,customers,orders,a,orders_customer,customers,orders_after"},
		{nil, &tableRef{Name: "z", Kind: kindTrigger, Parent: "audit"}, "audit,z,big,big_ins,customers,orders,orders_customer,customers,orders_after"},
		{find("big"), nil, "audit,customers,orders,orders_customer,customers,orders_after"},
		{find("big"), find("big"), "audit,big,big_ins,customers,orders,orders_customer,customers,orders_after"},
		{find("big"), &tableRef{Name: "p", Kind: kindView}, "audit,customers,orders,orders_customer,customers,orders_after,p,big_ins"},
		{find("orders_after"), &tableRef{Name: "b", Kind: kindTrigger, Parent: "orders"}, "audit,big,big_ins,customers,orders,orders_customer,b,customers"},
	} {
		var got []string
		for _, x := range putObject(list, c.old, c.ref) {
			got = append(got, x.Name)
		}
		if s := strings.Join(got, ","); s != c.want {
			t.Errorf("%v -> %v:\n got %s\nwant %s", c.old, c.ref, s, c.want)
		}
	}
}

func TestDropObjects(t *testing.T) {
	m := objectModel(t, false)
	for _, x := range []struct{ kind, name string }{{kindIndex, "orders_customer"}, {kindTrigger, "customers"}, {kindView, "big"}} {
		m = pressRun(t, onEntry(t, m, x.kind, x.name), "x")
		if m.dialog != dlgDrop {
			t.Fatalf("%s: dialog %v, status %s", x.name, m.dialog, m.status)
		}
		for _, h := range []int{10, 16, 30} {
			m.height = h
			if dlg := m.viewDrop(); strings.Count(dlg, "\n")+1 > h || !strings.Contains(dlg, "no undo") {
				t.Errorf("%s at height %d:\n%s", x.name, h, dlg)
			}
		}
		if x.kind == kindView && !strings.Contains(m.viewDrop(), "big_ins") {
			t.Error("the triggers of the view are not named")
		}
		m = pressRun(t, m, "n")
		m = pressRun(t, onEntry(t, m, x.kind, x.name), "x", "y")
		if m.dialog != dlgNone || m.statusKind != stOk {
			t.Fatalf("%s: %s", x.name, m.status)
		}
	}
	if got := listText(m); got != "audit,customers,orders,tr orders_after" {
		t.Fatalf("after deleting: %s", got)
	}
	m = pressRun(t, m, "r")
	if got := listText(m); got != "audit,customers,orders,tr orders_after" {
		t.Fatalf("after refresh: %s", got)
	}
}

func TestObjectKeysRefused(t *testing.T) {
	m := objectModel(t, true)
	for _, k := range []string{"n", "v", "i", "t", "e", "x"} {
		got := pressRun(t, onEntry(t, m, kindIndex, "orders_customer"), k)
		if got.dialog != dlgNone || got.statusKind != stErr {
			t.Errorf("--readonly, key %s: %v %s", k, got.dialog, got.status)
		}
	}
	m = objectModel(t, false)
	for _, k := range []string{"e", "x"} {
		got := pressRun(t, onEntry(t, m, kindTable, "orders"), k)
		if got.dialog != dlgNone || !strings.Contains(got.status, "Tables cannot") {
			t.Errorf("table, key %s: %v %s", k, got.dialog, got.status)
		}
	}
	if got := pressRun(t, onEntry(t, m, kindView, "big"), "i"); got.dialog != dlgNone || got.statusKind != stErr {
		t.Errorf("index on a view: %s", got.status)
	}
}

// newDB creates an empty database file and opens it.
func newDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return mustOpen(t, path, false)
}

// A dialog that was loading must not open over something else: a typed "y"
// would answer the delete question.
func TestLateObjectDialog(t *testing.T) {
	m := onEntry(t, objectModel(t, false), kindTrigger, "orders_after")
	ref, _ := m.cursorTable()
	m.cur, m.loaded = tableRef{Name: "orders", Kind: kindTable}, true // for tab
	for _, key := range []string{"/", "tab", "?"} {
		busy := pressRun(t, m, key)
		busy.loading = true
		before := busy.dialog
		for _, msg := range []tea.Msg{fetchObject(m.db, ref, "x")(), fetchObject(m.db, ref, "e")(),
			fetchIndexColumns(m.db, tableRef{Name: "orders", Kind: kindTable})()} {
			if got := sendMsg(busy, msg); got.dialog != before || got.loading {
				t.Errorf("after %s, %T: dialog %v, loading %v", key, msg, got.dialog, got.loading)
			}
		}
	}
}

func TestQuitDuringChange(t *testing.T) {
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTrigger, "orders_after"), "x")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	m = next.(model)
	if !strings.Contains(m.viewDrop(), "esc stops") {
		t.Errorf("the dialog does not show that it is working:\n%s", m.viewDrop())
	}
	next, quit := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = next.(model)
	if quit != nil {
		t.Fatal("quit before the change stopped")
	}
	if _, second := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); second == nil {
		t.Error("the second Ctrl+C does not quit")
	}
	msg := cmd().(schemaDoneMsg)
	if !errors.Is(msg.Err, context.Canceled) {
		t.Errorf("result: %v", msg.Err)
	}
	if _, quit = m.Update(msg); quit == nil {
		t.Fatal("no quit after the change stopped")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Error("not a quit")
	}
}

func TestUpdateOfRowid(t *testing.T) {
	db := newDB(t, t.TempDir()+"/o.db")
	mustExec(t, db, "CREATE TABLE t(a); CREATE TABLE w(a PRIMARY KEY) WITHOUT ROWID; CREATE VIEW v AS SELECT 1 a")
	for _, c := range []struct {
		sql string
		ok  bool
	}{
		{"CREATE TRIGGER x1 AFTER UPDATE OF rowid ON t BEGIN SELECT 1; END", true},
		{"CREATE TRIGGER x2 AFTER UPDATE OF OID, a ON T BEGIN SELECT 1; END", true},
		{"CREATE TRIGGER x3 AFTER UPDATE OF rowid ON w BEGIN SELECT 1; END", false},
		{"CREATE TRIGGER x4 INSTEAD OF UPDATE OF rowid ON v BEGIN SELECT 1; END", false},
	} {
		_, err := runSchemaChange(context.Background(), db, schemaChange{Kind: kindTrigger, SQL: c.sql})
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.sql, err)
		}
	}
}
