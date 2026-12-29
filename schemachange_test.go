package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var bg = context.Background()

// changeDB is a new database with these statements run in it.
func changeDB(t *testing.T, script string) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.db")
	db := newDB(t, path)
	mustExec(t, db, script)
	return db, path
}

func object(t *testing.T, db *sql.DB, kind, name string) *schemaObject {
	t.Helper()
	obj, err := readObject(bg, db, tableRef{Kind: kind, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return &obj
}

func oneText(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	var s sql.NullString
	if err := db.QueryRow(q).Scan(&s); err != nil {
		t.Fatal(q, err)
	}
	return s.String
}

const dumpSQL = "SELECT group_concat(type || name || tbl_name || sql, char(10)) FROM (SELECT * FROM sqlite_schema ORDER BY rowid)"

// refused checks the error, the file and that the connection still works.
func refused(t *testing.T, db *sql.DB, path string, c schemaChange, want string) {
	t.Helper()
	before := fileBytes(t, path)
	ref, err := runSchemaChange(bg, db, c)
	if err == nil {
		t.Errorf("accepted as %+v:\n%s", ref, c.SQL)
	} else if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q, want %q:\n%s", err, want, c.SQL)
	}
	if fileBytes(t, path) != before {
		t.Fatalf("file changed by:\n%s", c.SQL)
	}
	if _, err := db.Exec("BEGIN; ROLLBACK"); err != nil {
		t.Fatalf("connection: %v", err)
	}
}

func accepted(t *testing.T, db *sql.DB, c schemaChange) tableRef {
	t.Helper()
	ref, err := runSchemaChange(bg, db, c)
	if err != nil {
		t.Errorf("%v:\n%s", err, c.SQL)
	}
	return ref
}

func TestChangeRejections(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	const body = " AFTER INSERT ON plain BEGIN SELECT 1; END"
	for kind, list := range map[string][]string{
		kindIndex: {
			"", ";", "-- x", "CREATE", "CREATE INDEX", "CREATE INDEX n",
			"CREATE INDEX n ON plain(id); COMMIT",
			"CREATE INDEX n ON plain(id); PRAGMA user_version = 7",
			"CREATE INDEX n ON plain(id) /* ; */ ; -- ;\n DROP TABLE plain",
			"CREATE INDEX n ON plain([a;b]); COMMIT",
			"CREATE INDEX n ON plain(id) WHERE $x('); COMMIT; --')",
			"CREATE INDEX n ON plain(id) WHERE name = 'open",
			"CREATE INDEX n ON plain(id) \x00; COMMIT",
			"CREATE INDEX temp.n ON plain(id)", "CREATE INDEX other.n ON plain(id)", "CREATE INDEX n ON missing(id)",
			"CREATE INDEX n ON plain(typo)", "CREATE INDEX n ON good(id)", "CREATE INDEX plain ON plain(id)",
			"CREATE INDEX IF NOT EXISTS idx_plain ON plain(id)",
			"CREATE INDEX IDX_PLAIN ON plain(id)",
			"CREATE UNIQUE TABLE n(a)", "CREATE TABLE n(a)", "CREATE VIEW n AS SELECT 1", "CREATE TRIGGER n" + body,
			"DROP INDEX idx_plain", "EXPLAIN CREATE INDEX n ON plain(id)",
			"\uFEFFCREATE INDEX n ON plain(id)",
		},
		kindView: {
			"CREATE VIEW n AS SELECT 1; COMMIT; DROP TABLE plain", "CREATE VIEW n AS SELECT 1; END",
			"CREATE TEMP VIEW n AS SELECT 1", "create /**/ temporary view n AS SELECT 1",
			"CREATE VIEW temp.n AS SELECT 1", `CREATE VIEW "temp" . n AS SELECT 1`,
			"CREATE VIEW IF NOT EXISTS good AS SELECT 1", "CREATE VIEW IF NOT EXISTS plain AS SELECT 1",
			"CREATE VIEW good AS SELECT 1", "CREATE VIEW plain AS SELECT 1", "CREATE VIEW sqlite_v AS SELECT 1",
			"CREATE VIEW n AS SELECT * FROM missing", "CREATE VIEW n AS SELECT typo FROM plain",
			"CREATE VIEW n AS SELECT * FROM n", "CREATE VIEW n AS SELECT nofunction(1)",
			"CREATE VIEW n(a, b) AS SELECT 1", "CREATE VIEW n AS SELECT ?", "CREATE VIEW n AS SELECT * FROM broken",
			"CREATE INDEX n ON plain(id)", "CREATE UNIQUE VIEW n AS SELECT 1", "CREATE TABLE n(a)",
		},
		kindTrigger: {
			"CREATE TRIGGER n" + body + "; COMMIT", "CREATE TRIGGER n" + body + "; COMMIT; END",
			"CREATE TRIGGER n" + body + " COMMIT; END", "CREATE TRIGGER n" + body + "; SELECT 1; END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN SELECT 1;\uFEFFEND; COMMIT; DROP TABLE plain; SELECT 1; END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN SELECT 1; /* ; */ END /* */; COMMIT; END",
			"CREATE TRIGGER n; COMMIT; BEGIN; SELECT 1; END", "CREATE TRIGGER BEGIN; COMMIT; END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN; COMMIT; END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN END", "CREATE TRIGGER n AFTER INSERT ON plain BEGIN SELECT 1 END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN SELECT 1;", "CREATE TRIGGER n AFTER INSERT ON plain SELECT 1; END",
			"CREATE TRIGGER n AFTER INSERT ON plain BEGIN SELECT 1; COMMIT; END",
			"CREATE TEMP TRIGGER n" + body, "CREATE TEMPORARY TRIGGER n" + body, "CREATE TRIGGER temp.n" + body,
			"CREATE TRIGGER IF NOT EXISTS trg" + body, "CREATE TRIGGER trg" + body,
			"CREATE TRIGGER n AFTER INSERT ON temp.plain BEGIN SELECT 1; END",
			"CREATE TRIGGER n AFTER INSERT ON fts BEGIN SELECT 1; END",
			"CREATE TRIGGER n INSTEAD OF INSERT ON plain BEGIN SELECT 1; END",
			"CREATE TRIGGER n AFTER INSERT ON good BEGIN SELECT 1; END",
			"CREATE VIEW n AS SELECT 1", "CREATE TABLE n(a)",
		},
	} {
		for _, s := range list {
			refused(t, db, path, schemaChange{Kind: kind, SQL: s}, "")
			if kind == kindView {
				if p, err := runPreview(bg, db, s, nil); err == nil {
					t.Errorf("preview %+v of:\n%s", p, s)
				}
			}
		}
	}
	if got := oneText(t, db, "SELECT foreign_keys || (SELECT count(*) FROM temp.sqlite_schema) FROM pragma_foreign_keys"); got != "10" {
		t.Errorf("settings %s", got)
	}
}

func TestChangeAccepted(t *testing.T) {
	for _, vacuum := range []string{"0", "1", "2"} {
		path := testFile(t)
		db := mustOpen(t, path, false)
		mustExec(t, db, "PRAGMA auto_vacuum="+vacuum+"; VACUUM")
		weird := `we"ird [n] ü;--`
		for _, c := range []struct{ kind, sql, name, parent string }{
			{kindIndex, "CREATE INDEX n1 ON plain(id);", "n1", "plain"},
			{kindIndex, "-- a\ncreate unique index if not exists main.[n 2] ON PLAIN(id desc, lower(name)) where id > 0 ; ; -- b", "n 2", "plain"},
			{kindIndex, `CREATE INDEX "n;""3" ON 'we"ird [n] ü;--'("sel""ect" COLLATE "nocase", [a b] ASC) WHERE "a b" <> ';'`, `n;"3`, weird},
			{kindIndex, `CREATE INDEX n4 ON plain("lower"("name"), CAST("id" AS "text"))`, "n4", "plain"},
			{kindIndex, "CREATE INDEX n5 ON worowid(v, n)", "n5", "worowid"},
			{kindIndex, "CREATE INDEX n6 ON gen(b, c)", "n6", "gen"},
			{kindView, "CREATE VIEW main.v1 AS SELECT ';', CASE WHEN 1 THEN 2 END AS [e;] -- c", "v1", ""},
			{kindView, `CREATE VIEW IF NOT EXISTS "v;2"(a, "b") AS WITH x AS (SELECT 1) SELECT 1, id FROM plain, x ORDER BY 1;`, "v;2", ""},
			{kindView, "CREATE VIEW v3 AS SELECT '{\"a\":1}' ->> 'a' AS a, 1 AS a", "v3", ""},
			{kindTrigger, "CREATE TRIGGER n1 AFTER INSERT ON PLAIN BEGIN SELECT CASE WHEN NEW.id THEN 1 ELSE 2 END; SELECT 2; END;;", "n1", "plain"},
			{kindTrigger, "CREATE TRIGGER end INSERT ON main.plain WHEN CASE WHEN 1 THEN 1 END BEGIN SELECT 1 AS [;END];END -- x", "end", "plain"},
			{kindTrigger, `CREATE TRIGGER "BEGIN" DELETE ON 'we"ird [n] ü;--' BEGIN SELECT OLD."sel""ect", ';'; END`, "BEGIN", weird},
			{kindTrigger, `CREATE TRIGGER t3 UPDATE OF "sel""ect", [a b] ON "we""ird [n] ü;--" BEGIN SELECT 1; END`, "t3", weird},
			{kindTrigger, "CREATE TRIGGER plain AFTER UPDATE ON plain BEGIN SELECT RAISE(ABORT, 'no'); END", "plain", "plain"},
		} {
			ref := accepted(t, db, schemaChange{Kind: c.kind, SQL: c.sql})
			if want := (tableRef{Name: c.name, Kind: c.kind, Parent: c.parent, Rows: -1}); ref != want {
				t.Errorf("auto_vacuum %s: %+v, want %+v", vacuum, ref, want)
				continue
			}
			obj := object(t, db, c.kind, c.name)
			// The same text again, and then without it.
			if got := accepted(t, db, schemaChange{Kind: c.kind, SQL: obj.SQL, Old: obj}); got != ref {
				t.Errorf("replaced: %+v", got)
			}
			if again := object(t, db, c.kind, c.name); again.SQL != obj.SQL {
				t.Errorf("SQL became %s", again.SQL)
			}
			if vacuum != "0" {
				accepted(t, db, schemaChange{Kind: c.kind, Old: obj})
			}
		}
		if got := oneText(t, db, "PRAGMA integrity_check"); got != "ok" {
			t.Error(got)
		}
	}
}

// Random texts: whatever checkCreate accepts, SQLite reads as one statement.
func TestTriggerEndRandom(t *testing.T) {
	db, _ := changeDB(t, "CREATE TABLE t(a)")
	parts := []string{"BEGIN", "END", ";", ";", ";", "SELECT 1;", "SELECT 1", "COMMIT;", "PRAGMA user_version=7;", "CASE", "END;", "end",
		"SELECT CASE WHEN 1 THEN 2 END;", "WHEN 1 THEN 2", "'", `"`, "`", "[", "]", "';'", `"END"`, "/*", "*/", "--", "\n", "\uFEFF", "\f",
		"\v", "x'", "AS", "INSERT INTO t VALUES(1);", "DELETE FROM t;", "1e", "$", "\\", "UPDATE t SET a=1;", "WHEN", "ON t"}
	rnd := rand.New(rand.NewSource(1))
	valid, ran := 0, 0
	// First every byte in the critical place.
	texts := []string{"\u00a0", "\u0085", "\u2028", "\u200b", "\xef", "\xef\xbb"}
	for c := 0; c < 256; c++ {
		texts = append(texts, string([]byte{byte(c)}))
	}
	for i := 0; i < 60000; i++ {
		text := "CREATE TRIGGER x INSERT ON t "
		if i < len(texts) {
			text += "BEGIN SELECT 1; " + texts[i] + "END; COMMIT; SELECT 1"
		}
		if i%2 == 0 {
			text += "BEGIN SELECT 1; "
		}
		for n := rnd.Intn(9); n >= 0; n-- {
			text += parts[rnd.Intn(len(parts))] + strings.Repeat(" ", rnd.Intn(2))
		}
		if rnd.Intn(2) == 0 {
			text += " ; END"
		}
		stmt, err := checkCreate(kindTrigger, text)
		if err != nil {
			continue
		}
		valid++
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(stmt.SQL); err == nil {
			ran++
		}
		// A COMMIT or PRAGMA behind the first statement would show here.
		if err := tx.Rollback(); err != nil {
			t.Fatalf("transaction ended by:\n%s", text)
		}
		if got := oneText(t, db, "SELECT (SELECT count(*) FROM sqlite_schema) || user_version FROM pragma_user_version"); got != "10" {
			t.Fatalf("state %s after:\n%s", got, text)
		}
	}
	if ran < 100 || ran == valid {
		t.Errorf("%d accepted, %d ran: the test does not cover enough", valid, ran)
	}
}

func TestChangeStale(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	mustExec(t, db, "CREATE TRIGGER g1 INSTEAD OF DELETE ON good BEGIN SELECT 1; END")
	for _, c := range []struct{ kind, name, change, sql string }{
		{kindIndex, "idx_plain", "DROP INDEX idx_plain; CREATE INDEX idx_plain ON plain(amount)", "CREATE INDEX n ON plain(id)"},
		{kindTrigger, "trg", "DROP TRIGGER trg; CREATE TRIGGER trg DELETE ON plain BEGIN SELECT 1; END", "CREATE TRIGGER n DELETE ON plain BEGIN SELECT 1; END"},
		{kindView, "good", "CREATE TRIGGER g2 INSTEAD OF DELETE ON good BEGIN SELECT 1; END", "CREATE VIEW good AS SELECT 1"},
		{kindView, "good", "DROP VIEW good", "CREATE VIEW good AS SELECT 1"},
	} {
		old := object(t, db, c.kind, c.name)
		mustExec(t, mustOpen(t, path, false), c.change)
		want := "changed by another program; nothing was changed"
		if strings.HasPrefix(c.change, "DROP VIEW") {
			want = "no longer exists"
		}
		refused(t, db, path, schemaChange{Kind: c.kind, Old: old}, want)
		refused(t, db, path, schemaChange{Kind: c.kind, Old: old, SQL: c.sql}, want)
		if c.kind == kindView {
			if _, err := runPreview(bg, db, c.sql, old); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("preview: %v", err)
			}
		}
	}
}

func TestReplaceView(t *testing.T) {
	db, path := changeDB(t, `
		CREATE TABLE t(a, b); CREATE TABLE log(x); INSERT INTO t VALUES (1, 2);
		CREATE VIEW v AS SELECT a, b FROM t;
		CREATE TRIGGER z INSTEAD OF INSERT ON v BEGIN INSERT INTO log VALUES ('z'); END;
		CREATE TRIGGER other AFTER INSERT ON t BEGIN SELECT 1; END;
		CREATE TRIGGER a INSTEAD OF INSERT ON V BEGIN INSERT INTO log VALUES ('it''s'); END;
		CREATE TRIGGER u INSTEAD OF UPDATE OF b ON v BEGIN INSERT INTO t VALUES (NEW.a, NEW.b); END;
	`)
	const order = "SELECT group_concat(name || sql, '|') FROM (SELECT * FROM sqlite_schema WHERE type='trigger' AND name<>'other' ORDER BY rowid)"
	before := oneText(t, db, order)
	for _, s := range []string{"CREATE VIEW v AS SELECT b, a, 3 AS c FROM t", "CREATE VIEW V(b, a) AS SELECT 5, 6"} {
		accepted(t, db, schemaChange{Kind: kindView, SQL: s, Old: object(t, db, kindView, oneText(t, db, "SELECT name FROM sqlite_schema WHERE type='view'"))})
		if got := oneText(t, db, order); got != before {
			t.Errorf("triggers became %s\nwere %s", got, before)
		}
	}
	old := object(t, db, kindView, "V")
	refused(t, db, path, schemaChange{Kind: kindView, SQL: "CREATE VIEW w AS SELECT a, b FROM t", Old: old}, "trigger z of this view cannot be kept")
	refused(t, db, path, schemaChange{Kind: kindView, SQL: "CREATE VIEW v AS SELECT b FROM t", Old: old}, "trigger u would fail")
	refused(t, db, path, schemaChange{Kind: kindView, SQL: "CREATE VIEW v AS SELECT a FROM t", Old: old}, "trigger u would fail")
	mustExec(t, db, "UPDATE v SET b = 9; INSERT INTO v(a) VALUES (1)")

	accepted(t, db, schemaChange{Kind: kindView, Old: old})
	if got := oneText(t, db, "SELECT group_concat(name) FROM sqlite_schema"); got != "t,log,other" {
		t.Error("left: " + got)
	}
	// Without triggers a view can be renamed.
	mustExec(t, db, "CREATE VIEW v AS SELECT 1")
	if ref := accepted(t, db, schemaChange{Kind: kindView, SQL: "CREATE VIEW w AS SELECT 1", Old: object(t, db, kindView, "v")}); ref.Name != "w" {
		t.Errorf("%+v", ref)
	}
	refused(t, db, path, schemaChange{Kind: kindView, SQL: "CREATE VIEW IF NOT EXISTS t AS SELECT 1", Old: object(t, db, kindView, "w")}, "")
}

// A broken view or trigger can still be repaired or deleted.
func TestRepairBroken(t *testing.T) {
	db, _ := changeDB(t, `
		CREATE TABLE t(a, b);
		CREATE VIEW v AS SELECT * FROM missing;
		CREATE TRIGGER v1 INSTEAD OF INSERT ON v BEGIN SELECT NEW.nope; END;
		CREATE TRIGGER bad AFTER UPDATE OF nope ON t BEGIN SELECT * FROM missing; END;
		CREATE TRIGGER bad2 AFTER INSERT ON t BEGIN SELECT * FROM missing; END;
	`)
	accepted(t, db, schemaChange{Kind: kindView, SQL: "CREATE VIEW v AS SELECT 1 AS a", Old: object(t, db, kindView, "v")})
	accepted(t, db, schemaChange{Kind: kindTrigger, SQL: "CREATE TRIGGER good AFTER UPDATE OF a ON t BEGIN SELECT 1; END", Old: object(t, db, kindTrigger, "bad")})
	accepted(t, db, schemaChange{Kind: kindView, Old: object(t, db, kindView, "v")})
	accepted(t, db, schemaChange{Kind: kindTrigger, Old: object(t, db, kindTrigger, "bad2")})
	mustExec(t, db, "INSERT INTO t VALUES (1, 2); UPDATE t SET a = 2")
}

const triggerTables = `
	CREATE TABLE t(id INTEGER PRIMARY KEY, a TEXT NOT NULL, b UNIQUE);
	CREATE TABLE wr(k TEXT NOT NULL, v, PRIMARY KEY(k)) WITHOUT ROWID;
	CREATE TABLE st(i INTEGER NOT NULL, x ANY, y BLOB NOT NULL) STRICT;
	CREATE TABLE gen(b AS (z + 1), c AS (z * 2) STORED, z INT NOT NULL CHECK(z > 0));
	CREATE TABLE "o""dd t"("select" NOT NULL, "a;b", [c d], 'e''f');
	CREATE VIEW v AS SELECT id, a, 1 AS a FROM t;
	CREATE VIEW "v w"("x y") AS SELECT count(*) FROM t;
`

func TestTriggerCheckNoFalseErrors(t *testing.T) {
	db, _ := changeDB(t, triggerTables)
	bodies := []string{
		"SELECT 1;",
		"SELECT RAISE(ABORT, 'no') WHERE 0;",
		"INSERT INTO t(a, b) VALUES ('x', 1) ON CONFLICT(b) DO UPDATE SET a = excluded.a;",
		"UPDATE t SET a = wr.v FROM wr WHERE wr.k = t.a;",
		"DELETE FROM wr WHERE k IN (SELECT \"select\" FROM \"o\"\"dd t\"); INSERT OR IGNORE INTO st VALUES (1, 2, x'00');",
		"REPLACE INTO wr VALUES ('a', CASE WHEN 1 THEN 2 END); WITH q AS (SELECT 1) SELECT * FROM q; VALUES (1);",
	}
	for _, table := range []string{"t", "wr", "st", "gen", `"o""dd t"`, "v", `"v w"`} {
		when := []string{"", "BEFORE ", "AFTER "}
		if strings.Contains(table, "v") {
			when = []string{"INSTEAD OF "}
		}
		events := []string{"INSERT", "UPDATE", "DELETE"}
		switch table {
		case "gen":
			events = append(events, "UPDATE OF b, z", "UPDATE OF Z")
		case `"o""dd t"`:
			events = append(events, `UPDATE OF "a;b", [c d], 'e''f'`, "UPDATE OF `SELECT`")
		case "v":
			events = append(events, `UPDATE OF "a:1", ID`)
		case `"v w"`:
			events = append(events, `UPDATE OF [x y]`)
		}
		for _, w := range when {
			for _, e := range events {
				for i, b := range bodies {
					s := fmt.Sprintf("CREATE TRIGGER \"tr %d\" %s%s ON %s FOR EACH ROW BEGIN %s END", i, w, e, table, b)
					if accepted(t, db, schemaChange{Kind: kindTrigger, SQL: s}).Name != "" {
						accepted(t, db, schemaChange{Kind: kindTrigger, Old: object(t, db, kindTrigger, fmt.Sprintf("tr %d", i))})
					}
				}
			}
		}
	}
}

func TestTriggerCheck(t *testing.T) {
	db, path := changeDB(t, triggerTables)
	bad := map[string]string{
		"AFTER INSERT ON t BEGIN SELECT * FROM missing; END":             "every INSERT on t would fail",
		"AFTER DELETE ON t BEGIN SELECT OLD.nope; END":                   "every DELETE on t would fail",
		"AFTER DELETE ON t BEGIN SELECT NEW.id; END":                     "every DELETE on t would fail",
		"AFTER UPDATE ON t BEGIN UPDATE t SET nope = 1; END":             "every UPDATE on t would fail",
		"AFTER UPDATE OF b ON t BEGIN SELECT 1 FROM missing; END":        "every UPDATE on t would fail",
		"AFTER UPDATE OF c, z ON gen BEGIN SELECT 1 FROM missing; END":   "every UPDATE on gen would fail",
		"AFTER UPDATE OF c ON gen BEGIN SELECT 1; END":                   "generated column",
		"AFTER UPDATE OF a, nope ON t BEGIN SELECT 1; END":               "nope in UPDATE OF is not a column of t",
		"INSTEAD OF UPDATE OF nope ON v BEGIN SELECT 1; END":             "nope in UPDATE OF is not a column of v",
		"INSTEAD OF INSERT ON v BEGIN INSERT INTO t(nope) VALUES(1);END": "every INSERT on v would fail",
		"INSTEAD OF DELETE ON v BEGIN SELECT 1 FROM missing; END":        "every DELETE on v would fail",
		"INSERT ON t WHEN NEW.nope BEGIN SELECT 1; END":                  "every INSERT on t would fail",
		"INSERT ON t BEGIN SELECT nofunction(1); END":                    "every INSERT on t would fail",
		"INSERT ON t BEGIN INSERT INTO v(id) VALUES (1); END":            "every INSERT on t would fail",
	}
	run := func() {
		for s, want := range bad {
			refused(t, db, path, schemaChange{Kind: kindTrigger, SQL: "CREATE TRIGGER n " + s}, want)
		}
	}
	run()
	// Now everything is broken already: good ones pass, bad ones do not.
	mustExec(t, db, `
		CREATE TRIGGER b1 AFTER INSERT ON t BEGIN SELECT * FROM gone; END;
		CREATE TRIGGER "b""2" AFTER UPDATE ON T BEGIN SELECT * FROM gone; END;
		CREATE TRIGGER b3 AFTER DELETE ON t BEGIN SELECT * FROM gone; END;
		CREATE TRIGGER b4 INSTEAD OF INSERT ON v BEGIN SELECT * FROM gone; END;
		CREATE TRIGGER b5 INSTEAD OF DELETE ON v BEGIN SELECT * FROM gone; END;
		CREATE TRIGGER b6 AFTER UPDATE ON gen BEGIN SELECT * FROM gone; END;
	`)
	run()
	before := oneText(t, db, dumpSQL)
	for i, s := range []string{
		"INSERT ON t BEGIN SELECT 1; END", "UPDATE OF b ON t BEGIN SELECT 1; END", "DELETE ON t BEGIN SELECT 1; END",
		"INSTEAD OF INSERT ON v BEGIN SELECT 1; END", "INSTEAD OF DELETE ON v BEGIN SELECT 1; END", "UPDATE ON gen BEGIN SELECT 1; END",
	} {
		accepted(t, db, schemaChange{Kind: kindTrigger, SQL: fmt.Sprintf("CREATE TRIGGER n%d %s", i, s)})
	}
	if got := oneText(t, db, dumpSQL); !strings.HasPrefix(got, before+"\n") {
		t.Errorf("the check changed other objects:\n%s", got)
	}

	// A foreign key without its index breaks the table itself.
	mustExec(t, db, `CREATE TABLE c(p REFERENCES st(x))`)
	accepted(t, db, schemaChange{Kind: kindTrigger, SQL: "CREATE TRIGGER fk INSERT ON c BEGIN SELECT 1; END"})
}

func TestIndexNames(t *testing.T) {
	db, path := changeDB(t, `CREATE TABLE t(a, "b c"); INSERT INTO t VALUES (1, 'x')`)
	for _, s := range []string{
		`t("typo")`, `t(a, ("typo") COLLATE nocase DESC)`, `t(lower("typo"))`, `t(a) WHERE "b c" = "x"`, `t(a || "a b")`,
	} {
		refused(t, db, path, schemaChange{Kind: kindIndex, SQL: "CREATE INDEX n ON " + s}, "t has no column")
	}
	accepted(t, db, schemaChange{Kind: kindIndex, SQL: `CREATE INDEX n ON "t"("A", "B c" COLLATE "nocase", "a" + 1) WHERE "b c" = 'typo'`})
}

func TestUniqueDuplicates(t *testing.T) {
	db, path := changeDB(t, `
		CREATE TABLE t(n INT, s TEXT COLLATE NOCASE, r REAL, b BLOB, w, d DATE);
		INSERT INTO t VALUES (1,'abc',1.5,x'0011',1,'2026-01-02'), (1,'ABC',1.5,x'0011',1,'2026-01-02'), (2,'d',2,x'02',NULL,NULL), (3,'e',3,x'03',NULL,NULL);
		CREATE TABLE many(v); INSERT INTO many SELECT value % 50 FROM (WITH RECURSIVE s(value) AS (SELECT 0 UNION ALL SELECT value+1 FROM s LIMIT 60000) SELECT * FROM s);
		CREATE TABLE odd("a""b, c)", x); INSERT INTO odd VALUES ('l1' || char(10) || char(27) || printf('%.*c', 5000, 'y'), 1), ('l1' || char(10) || char(27) || printf('%.*c', 5000, 'y'), 1);
	`)
	for s, want := range map[string]string{
		"t(n)":                                   "not unique: 1 (2 times)",
		"t(n DESC, r ASC)":                       "not unique: 1 + 1.5 (2 times)",
		"t(s)":                                   "' (2 times)",
		"t(b)":                                   "not unique: BLOB 2 B: 0011 (2 times)",
		"t(d)":                                   "not unique: '2026-01-02' (2 times)",
		"t(n + 1)":                               "not unique: 2 (2 times)",
		"t(substr(s, 1, 1) COLLATE NOCASE)":      "' (2 times)",
		"t(coalesce(w, 7), 'k' || 1) WHERE n>=2": "not unique: 7 + 'k1' (2 times)",
		"t(n) WHERE n = 1 OR n = 2 -- x":         "not unique: 1 (2 times)",
		"many(v)":                                "0 (1,200 times), 1 (1,200 times), 2 (1,200 times), and more",
		`odd("a""b, c)", x)`:                     "(2 times)",
	} {
		c := schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX n ON " + s}
		refused(t, db, path, c, want)
		_, err := runSchemaChange(bg, db, c)
		if len(err.Error()) > 300 || clean(err.Error()) != err.Error() {
			t.Errorf("not short and safe: %q", err)
		}
	}
	accepted(t, db, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX n1 ON t(w)  WHERE n > 1"}) // NULLs
	accepted(t, db, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX n2 ON t(s COLLATE BINARY)"})
	// The old index survives a failed replacement.
	refused(t, db, path, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX n2 ON t(n)", Old: object(t, db, kindIndex, "n2")}, "not unique")
}

func TestForeignKeyIndex(t *testing.T) {
	db, path := changeDB(t, `
		CREATE TABLE p(id INTEGER PRIMARY KEY, a, b);
		CREATE UNIQUE INDEX pa ON p(a);
		CREATE UNIQUE INDEX pb ON p(b);
		CREATE INDEX pn ON p(b, a);
		CREATE TABLE c(x REFERENCES P(a));
		CREATE TABLE old_problem(x, y, FOREIGN KEY(x, y) REFERENCES p(b, a));
	`)
	// old_problem already breaks every DELETE on p.
	pa := object(t, db, kindIndex, "pa")
	refused(t, db, path, schemaChange{Kind: kindIndex, Old: pa}, "every INSERT on c would fail after this change")
	refused(t, db, path, schemaChange{Kind: kindIndex, SQL: "CREATE INDEX pa ON p(a)", Old: pa}, "foreign key mismatch")
	refused(t, db, path, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX pa ON p(a) WHERE a > 0", Old: pa}, "foreign key mismatch")
	refused(t, db, path, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX pa ON p(a, b)", Old: pa}, "foreign key mismatch")
	accepted(t, db, schemaChange{Kind: kindIndex, SQL: "CREATE UNIQUE INDEX pa2 ON p(a DESC)", Old: pa})
	accepted(t, db, schemaChange{Kind: kindIndex, Old: object(t, db, kindIndex, "pb")})
	accepted(t, db, schemaChange{Kind: kindIndex, Old: object(t, db, kindIndex, "pn")})

	// A second index of the same columns is enough.
	mustExec(t, db, "CREATE UNIQUE INDEX pa3 ON p(a)")
	accepted(t, db, schemaChange{Kind: kindIndex, Old: object(t, db, kindIndex, "pa2")})
}

// Triggers can depend on indexes and views as well.
func TestTriggerDependencies(t *testing.T) {
	db, path := changeDB(t, `
		CREATE TABLE t(a, b); CREATE TABLE u(k, n);
		CREATE UNIQUE INDEX uk ON u(k);
		CREATE VIEW v AS SELECT a FROM t;
		CREATE TRIGGER t1 INSERT ON t BEGIN INSERT INTO u VALUES (NEW.a, 1) ON CONFLICT(k) DO UPDATE SET n = n + 1; END;
		CREATE TRIGGER t2 DELETE ON t BEGIN INSERT INTO u SELECT a, 1 FROM v; END;
	`)
	refused(t, db, path, schemaChange{Kind: kindIndex, Old: object(t, db, kindIndex, "uk")}, "the trigger t1 would fail after this change")
	refused(t, db, path, schemaChange{Kind: kindView, Old: object(t, db, kindView, "v")}, "the trigger t2 would fail after this change")
	accepted(t, db, schemaChange{Kind: kindTrigger, Old: object(t, db, kindTrigger, "t2")})
	accepted(t, db, schemaChange{Kind: kindView, Old: object(t, db, kindView, "v")})
}

// The comparison works without the text check.
func TestChangedObject(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for s, ok := range map[string]bool{
		"CREATE INDEX n ON plain(id)":                               true,
		"CREATE INDEX n ON plain(id); CREATE INDEX m ON plain(id)":  false,
		"CREATE INDEX n ON plain(id); DROP INDEX idx_plain":         false,
		"CREATE INDEX n ON plain(id); CREATE TEMP TABLE x(a)":       false,
		"CREATE INDEX n ON plain(id); PRAGMA user_version=7":        false,
		"CREATE INDEX n ON plain(id); PRAGMA defer_foreign_keys=ON": false,
		"CREATE VIEW n AS SELECT 1":                                 false,
		"SELECT 1":                                                  false,
	} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		before, err1 := readSchema(bg, tx)
		_, err2 := tx.Exec(s)
		after, err3 := readSchema(bg, tx)
		if err := errors.Join(err1, err2, err3); err != nil {
			t.Fatal(s, err)
		}
		if _, err := changedObject(before, after, schemaChange{Kind: kindIndex, SQL: s}); (err == nil) != ok {
			t.Errorf("%s: %v", s, err)
		}
		tx.Rollback()
	}
}

const countTo = "WITH RECURSIVE s(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM s LIMIT %d) "

func TestChangeCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("creates a large table")
	}
	path := filepath.Join(t.TempDir(), "large.db")
	db := newDB(t, path)
	mustExec(t, db, "PRAGMA synchronous=OFF; CREATE TABLE t(a, b); INSERT INTO t "+fmt.Sprintf(countTo, 2_000_000)+
		"SELECT x * 7919 % 1000003, x / 2 FROM s; CREATE INDEX small ON t(a) WHERE a < 5")
	before := oneText(t, db, dumpSQL)
	for _, c := range []schemaChange{
		{Kind: kindIndex, SQL: "CREATE INDEX n ON t(a)"},
		{Kind: kindIndex, SQL: "CREATE INDEX n ON t(a)", Old: object(t, db, kindIndex, "small")},
	} {
		for _, wait := range []time.Duration{0, 50 * time.Millisecond, 400 * time.Millisecond} {
			ctx, cancel := context.WithCancel(bg)
			var stopped time.Time
			timer := time.AfterFunc(wait, func() { stopped = time.Now(); cancel() })
			if wait == 0 {
				timer.Stop()
				stopped = time.Now()
				cancel()
			}
			_, err := runSchemaChange(ctx, db, c)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("after %v: %v", wait, err)
			}
			took := time.Since(stopped)
			t.Logf("stop after %v took %v", wait, took)
			if took > time.Second {
				t.Errorf("stopping took %v", took)
			}
			if got := oneText(t, db, dumpSQL); got != before {
				t.Fatalf("changed: %s", got)
			}
		}
	}
	// The connection is still good for the next change.
	accepted(t, db, schemaChange{Kind: kindIndex, SQL: "CREATE INDEX n ON t(a) WHERE a = 1"})
	if got := oneText(t, db, "SELECT count(*) FROM t"); got != "2000000" {
		t.Error(got)
	}
}

func TestChangeLocked(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	other := mustOpen(t, path, false)
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	c := schemaChange{Kind: kindIndex, SQL: "CREATE INDEX n ON plain(id)"}
	ctx, cancel := context.WithCancel(bg)
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	if _, err := runSchemaChange(ctx, db, c); !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Errorf("stopped while waiting: %v after %v", err, time.Since(start))
	}
	if !testing.Short() {
		start = time.Now()
		_, err = runSchemaChange(bg, db, c)
		if d := time.Since(start); err == nil || !strings.Contains(err.Error(), "locked") || d < 4*time.Second || d > 7*time.Second {
			t.Errorf("%v after %v", err, d)
		}
	}
	tx.Rollback()
	accepted(t, db, c)
}

func TestPreview(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	mustExec(t, db, "CREATE TRIGGER g1 INSTEAD OF DELETE ON good BEGIN SELECT OLD.name; END")
	before := fileBytes(t, path)
	preview := func(s string, old *schemaObject) viewPreview {
		t.Helper()
		p, err := runPreview(bg, db, s, old)
		if err != nil {
			t.Errorf("%v:\n%s", err, s)
		}
		if fileBytes(t, path) != before {
			t.Fatal("file changed")
		}
		return p
	}
	p := preview("CREATE VIEW n AS SELECT born, amount, pic, name, 'a' || char(10, 27) AS [x\x1b\"y], NULL AS z, 1 AS z FROM plain ORDER BY id DESC;", nil)
	want := []string{`"x"`, "1e+300", "BLOB 0 B", "10%_x", "a" + gl.Newline + "?", "NULL", "1"}
	if len(p.Rows) != 3 || p.More || !slices.Equal(p.Cols, []string{"born", "amount", "pic", "name", `x?"y`, "z", "z:1"}) {
		t.Fatalf("%+v", p)
	}
	want[0] = "x"
	if !slices.Equal(p.Rows[0], want) {
		t.Errorf("%q", p.Rows[0])
	}
	if r := p.Rows[2]; r[0] != "2026-01-02" || r[1] != "1.0" || r[2] != "BLOB 10 B: 0011223344556677..." {
		t.Errorf("%q", r)
	}
	for n, more := range map[int]bool{0: false, 20: false, 21: true} {
		p := preview(fmt.Sprintf("CREATE VIEW n AS SELECT id FROM many LIMIT %d", n), nil)
		if len(p.Rows) != minInt(n, previewRows) || p.More != more || len(p.Cols) != 1 {
			t.Errorf("%d rows: %d, %v", n, len(p.Rows), p.More)
		}
	}
	good := object(t, db, kindView, "good")
	if p := preview("CREATE VIEW good AS SELECT 5 AS name", good); len(p.Rows) != 1 || p.Rows[0][0] != "5" {
		t.Errorf("%+v", p)
	}
	if _, err := runPreview(bg, db, "CREATE VIEW good AS SELECT 5 AS x", good); err == nil || !strings.Contains(err.Error(), "g1") {
		t.Errorf("lost column: %v", err)
	}

	endless := "CREATE VIEW n AS WITH RECURSIVE s(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM s) SELECT x FROM s WHERE x < 3"
	ctx, cancel := context.WithCancel(bg)
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	if _, err := runPreview(ctx, db, endless, nil); !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
	if !testing.Short() {
		start = time.Now()
		_, err := runPreview(bg, db, endless, nil)
		if d := time.Since(start); err == nil || !strings.Contains(err.Error(), "longer than 3 seconds") || d > 4*time.Second {
			t.Errorf("%v after %v", err, d)
		}
	}
	preview("CREATE VIEW n AS SELECT 1", nil)
}

func TestEditableSQL(t *testing.T) {
	for in, want := range map[string]string{
		"CREATE VIEW v AS\r\n\tSELECT 1,\r2":        "CREATE VIEW v AS\n    SELECT 1,\n2",
		"SELECT 'a\nb', 'ü€😀' -- t\tx\r\n+1":        "SELECT 'a\nb', 'ü€😀' -- t    x\n+1",
		"SELECT 1 -- a\rb\n":                        "SELECT 1 -- a b\n",
		"SELECT 1 /* a\rb\x1b\xff\uFFFD '\t*/, 2\f": "SELECT 1 /* a\nb ?? '    */, 2 ",
		"SELECT /*/ -- */ 1\r/**/--\r":              "SELECT /*/ -- */ 1\n/**/-- ",
		"":                                          "",
	} {
		got, err := editableSQL(in)
		if err != nil || got != want {
			t.Errorf("%q\n got %q %v\nwant %q", in, got, err, want)
			continue
		}
		area := newArea()
		area.SetValue(got)
		if area.Value() != got {
			t.Errorf("the text area changes %q", got)
		}
		a, _ := sqlTokens(in)
		b, _ := sqlTokens(got)
		if !slices.EqualFunc(a, b, func(x, y sqlToken) bool { return x.Text == y.Text }) {
			t.Errorf("tokens changed: %q", got)
		}
	}
	for _, in := range []string{
		"SELECT 'a\tb'", "SELECT \"a\tb\"", "SELECT [a\tb]", "SELECT `a\tb`", "SELECT 'a\r\nb'", "SELECT 'a\rb'", "SELECT 'a\x1b'",
		"SELECT 'a\xff'", "SELECT 'a\uFFFD'", "SELECT a\xff", "SELECT '\u0085'", "SELECT 'open",
		strings.Repeat("\n", areaMaxLines), strings.Repeat("\r", areaMaxLines),
	} {
		if got, err := editableSQL(in); err == nil || !strings.Contains(err.Error(), "can only be viewed") {
			t.Errorf("%.30q: %.30q %v", in, got, err)
		}
	}
	if _, err := editableSQL(strings.Repeat("\n", areaMaxLines-1)); err != nil {
		t.Error(err)
	}
}
