# sqliteditor design notes

Decisions and their reasons, for future developers and AI coding agents. When you change one of these behaviours, update the matching section.

Version covered: **0.1.0**

## 1. Origin and scope

sqliteditor started as a copy of [pgeditor](https://github.com/3pplus/pgeditor) 0.3.0 (commit b3a5f28). User decisions: a separate repository instead of one program for both databases, the name, the optional `--readonly` flag, and read-only BLOBs in the first version.

A shared code base was rejected because pgeditor passes its PostgreSQL connection type through all layers, and the two databases differ most where the code is most delicate (types, row identity, catalog).

`text.go` and `theme.go` are nearly identical in both projects. The reasons for layout, selection colours, glyph choice, width measurement, dialogs and input routing are in pgeditor's DESIGN.md, sections 2-10, and apply here too.

## 2. Driver

`modernc.org/sqlite`: BSD-3-Clause, SQLite translated to Go, so `CGO_ENABLED=0` cross-compiling to Linux, FreeBSD and Windows works. It includes `dbstat` and FTS5. `mattn/go-sqlite3` needs a C compiler for every target. The cost is slower CPU-bound work.

The version of `modernc.org/libc` must be the one in the driver's own go.mod. Do not upgrade it separately; upgrade the driver and run `go mod tidy`.

## 3. Opening (`dataSource`)

- The path becomes an escaped `file:` URI. Only in this form does SQLite apply `mode`; in a plain path the driver drops it and would create missing files.
- `mode=rw` never creates a file, so a typing error does not leave an empty database behind.
- `--readonly` uses `mode=ro` (the actual protection) plus `query_only`. The interface also refuses the keys, but the guarantee does not depend on it. There is no fallback to write mode.
- `foreign_keys=1`: a table editor must not create orphans silently.
- `defensive=1`: no writes to shadow tables, no schema corruption through SQL.
- `txlock=immediate`: a change takes the write lock at the start, so waiting for a lock happens in one place. Lock wait is 5 seconds.
- One connection (`SetMaxOpenConns(1)`), and one command at a time through `model.loading`.

## 4. Row identity (`matchRow`)

pgeditor refuses to edit tables without a primary key. In SQLite nearly every table has a rowid, so all tables are editable.

The rowid alone is not safe: `VACUUM` may renumber rows of tables without `INTEGER PRIMARY KEY`, and another program may have changed the row. So every value on screen is compared too, with its type:

- `typeof(c) = ?`, because `1` and `1.0` are equal in SQL.
- `COLLATE BINARY`, because a `NOCASE` column treats `ABC` and `abc` as equal.
- BLOBs by length and first 8 bytes; loading them in full would be expensive.

`WITHOUT ROWID` tables use the primary key; its BLOB columns are loaded in full for that. If columns named `rowid`, `_rowid_` and `oid` hide the rowid, only the values are compared.

`changeOne` runs the statement in a transaction and commits only if exactly one row was affected. Identical rows without a reachable rowid are therefore refused rather than both changed.

## 5. Types (`value.go`)

The type belongs to the value, so `typeof()` is read for every cell. Alignment, the status bar and the edit dialog use the value's type, not the column's.

- Values are read with their native type, not cast to text. Casting a real to text loses digits, and the comparison in section 4 would fail.
- The `CASE typeof(...)` expression in `readPage` also hides the declared type from the driver, which would otherwise convert `DATE` and `DATETIME` text to time values.
- Input keeps the old value's type where it can (`typedInput`). SQLite's affinity then applies as usual. If the type still changes, the status line says so.
- Reals always show a decimal point or exponent, and are written with the shortest text that reads back as the same number.

## 6. Editing limits

- **No length limit on inputs.** Bubbles' `CharLimit` silently cuts the value, and saving would lose the rest.
- **Line breaks and control characters:** the one-line input replaces them. The grid compares the input with the original after `SetValue` and refuses to edit when they differ. A multi-line editor would lift this limit.
- **Unchanged input** is not written. This also avoids turning `NULL` into an empty string by pressing Enter twice.
- **BLOBs** are read-only: hex editing in a one-line input is error-prone. A `NULL` in a column declared as BLOB is read-only as well, because typed input would be stored as text.

## 7. State while loading

Opening a table clears the old rows at once (`loaded = false`). If the new table cannot be read (for example a broken view), no edit can reach it with the old table's rows. Keys that start a command or a row dialog are refused while a page is loading, because the row under the cursor may change.

## 8. Table list

Names come from `sqlite_schema`, kinds from `PRAGMA table_list`. Internal `sqlite_*` tables are hidden. Shadow tables are listed because they explain where the space goes, but are read-only.

SQLite has no row estimates, so counts are exact with limits: 1 second per table, 4 seconds in total. Sizes come from `dbstat`, which reads the whole file, with a limit of 2 seconds. The list is refreshed on return from the grid only if rows were changed.

## 9. Search

`LIKE` ignores case only for ASCII, so `sqliteditor_match` is registered as an SQL function and compares with Go's Unicode lower-casing. It searches the text as displayed. BLOBs are skipped.

## 10. DDL

`sqlite_schema.sql` holds the statements as their author wrote them, so nothing is reconstructed. The highlighter ignores case for that reason, and its keyword list leaves out common column names. It is a per-line tokenizer that carries open literals and block comments to the next line.

## 11. Display safety

Table names, column names and declared types can contain any character in SQLite, including escape sequences. Everything from the file goes through `clean` before drawing, not only cell values (`tableRef.Display`, `colInfo.typeDisplay`).

## 12. Build script

`buildall.sh` empties `dist/` but keeps `dist/.gitignore`, which is tracked. pgeditor's version of the script deletes it with the folder.

## 13. Testing done for 0.1.0

- `go test ./...`: every storage class, BLOB keys, hidden rowids, STRICT and generated columns, unusual names, stale rows, locks, foreign keys, search, paging, read-only (file unchanged byte for byte), WAL and invalid files.
- The program was driven in an emulated terminal on Linux at 110x26 and 80x20: edit, add, delete, `NULL`, search, DDL and saving, `--readonly`, `--ascii`, a 12-million-row file, and WAL in a folder without write access.
- Cross-compiled for FreeBSD and Windows, but not run there.
