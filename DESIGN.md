# sqliteditor design notes

Decisions and their reasons, for future developers and AI coding agents. When you change one of these behaviours, update the matching section.

Version covered: **0.4.0**

## 1. Origin and scope

sqliteditor started as a copy of [pgeditor](https://github.com/3pplus/pgeditor) 0.3.0 (commit b3a5f28). User decisions: a separate repository instead of one program for both databases, the name, the optional `--readonly` flag, and read-only BLOBs in the first version. For 0.2.0 the user asked for multi-line editing, sorting by column, BLOBs to and from files, and creating tables (not databases). Changing or deleting tables was left out on purpose. For 0.3.0 the user asked for creating views, indexes and triggers, for seeing and editing triggers, and for one key per action instead of a menu; no key may mean something different in upper case.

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
- **Line breaks and control characters:** the one-line input replaces them. The grid compares the input with the original after `SetValue` and refuses to edit when they differ. Text with line breaks goes to the multi-line editor (section 13).
- **Unchanged input** is not written. This also avoids turning `NULL` into an empty string by pressing Enter twice.
- **BLOBs** are never edited as text: hex editing in an input is error-prone. They are exchanged with files (section 15). A `NULL` in a column declared as BLOB is treated the same way, because typed input would be stored as text.

## 7. State while loading

Opening a table clears the old rows at once (`loaded = false`). If the new table cannot be read (for example a broken view), no edit can reach it with the old table's rows. Keys that start a command or a row dialog are refused while a page is loading, because the row under the cursor may change.

Page, search and sort are parameters of the load and are taken over from its result (`tableLoadedMsg`). After a failed load they still describe the rows on screen.

While a change or a file is being saved, its dialog takes no keys except Ctrl+C. Esc would look like a cancel although the change goes on, and the input would be lost if it fails.

## 8. Table list

Names come from `sqlite_schema`, kinds from `PRAGMA table_list`. Internal `sqlite_*` tables are hidden. Shadow tables are listed because they explain where the space goes, but are read-only.

SQLite has no row estimates, so counts are exact with limits: 1 second per table, 4 seconds in total. Sizes come from `dbstat`, which reads the whole file, with a limit of 2 seconds. The list is refreshed on return from the grid only if rows were changed.

Indexes and triggers stand below their table (`tableRef.Parent`); `o` hides them. Automatic indexes are not listed because they cannot be changed and are part of the table's DDL. A trigger can have the same name as a table, view or index, so entries are compared by `same` (kind and name), never by name alone. SQLite stores the table name of a trigger as typed in its statement; the parent is therefore matched without case.

## 9. Search

`LIKE` ignores case only for ASCII, so `sqliteditor_match` is registered as an SQL function and compares with Go's Unicode lower-casing. It searches the text as displayed. BLOBs are skipped.

## 10. DDL

`sqlite_schema.sql` holds the statements as their author wrote them, so nothing is reconstructed. The highlighter ignores case for that reason, and its keyword list leaves out common column names. It is a per-line tokenizer that carries open literals and block comments to the next line.

The file is written like a BLOB (section 15), with the same check of the target. In 0.1.0 the DDL could be saved over the open database, also with `--readonly`, because this write does not go through SQLite.

## 11. Display safety

Inputs have no width of their own. `sizeInput` sets it on the copy that is drawn and moves the visible part to the cursor; setting only the width leaves the old visible part, the whole value, and hides the cursor. The step through `CursorEnd` is needed.

Table names, column names and declared types can contain any character in SQLite, including escape sequences. Everything from the file goes through `clean` before drawing, not only cell values (`tableRef.Display`, `colInfo.typeDisplay`).

**Clipboard:** `clipMsg` carries the number of the key press that asked for it, and is dropped if another key came first. Reading the clipboard can be slow, and the text could otherwise land in another dialog or row. It is then handled like text pasted by the terminal. The multi-line editor uses the dialog id instead, since typing on is normal there.

## 12. Build script

`buildall.sh` empties `dist/` but keeps `dist/.gitignore`, which is tracked.

**SBOM:** one CycloneDX file per system in `sbom/`, written by `sbom.sh` with cyclonedx-gomod (Apache-2.0).

- The files are committed: they are visible on GitHub, also for users of `go install`, a normal build does not need the generator, and a wrong licence shows up in `git diff`. Detected licences are guesses, so look at them.
- A committed file can be outdated. `buildall.sh` therefore compares version and modules with each binary (`go version -m`) and stops if they differ.
- They are made from a binary (`bin` mode), so they list what is really inside. Windows needs more modules than Linux.
- They hold no checksum of the binary and no build data. The binary contains the git commit, so committing its checksum would change it. `SHA256SUMS` covers the archives. Without serial number and time, the files change only when the program does.
- The Go standard library is left out: its version depends on the Go that builds the program. `go version -m` shows it.
- The generator's version is fixed. It is built into a temporary directory and never enters `go.mod`.
- SQLite is added by the script. It is translated to Go inside `modernc.org/sqlite`, so the generator does not see it, and a scanner could not report a problem in SQLite. The version is read from that module.
- The generator reports wrong licences for `modernc.org/sqlite` (Apache-2.0) and `modernc.org/libc` (MIT). The script corrects both to BSD 3-Clause, and stops if their licence files no longer match.
- Checked for 0.4.0: the files pass the CycloneDX 1.6 schema, and the licences were compared with the licence file (or README) of each module. The build stops for a changed version, a missing module, a wrong module version and a missing file. The scripts were run on Linux only.

## 13. Multi-line editor (`multiline.go`, `editor.go`)

- **A value is opened only if the text area holds it unchanged.** The text area replaces tabs, control characters and invalid UTF-8 and stops at 10,000 lines. The text is compared after `SetValue`, and refused with the reason when it differs. U+FFFD is refused because it cannot be told from a replacement.
- **Line endings** are converted for editing and restored on saving. Text with mixed line endings is refused, since the original positions cannot be restored.
- **Pasting** too much is refused as a whole instead of cut. Pasted tabs become four spaces and control characters are dropped, always with a message.
- Runes are inserted directly, not sent as keys: pasted text such as `esc` would otherwise be taken for a key name. Clipboard results carry the id of the dialog, so a late answer cannot land in another one.
- **All text area updates go through `updateArea`**, which works around two faults in Bubbles 1.0.0: Alt+Left and Alt+B never return if no word is before the cursor, and Delete on the last character of a line also joins the next line. Check both before removing it.
- While a save is running, keys other than Ctrl+C are refused; a failed save keeps the text. Esc asks before changed text is dropped, Ctrl+C does not.
- Time per key (measured on the development machine): 56-141 ms with 5,000 lines, up to 1 s with a single line of 1 MB. The cause is the text area, which wraps all lines again on every key.

## 14. Sorting (`sort.go`)

- The order is one `ORDER BY` term before the default order, so SQLite sorts the whole table. Sorting the 100 rows on screen would be misleading.
- The primary key and the rowid follow as further terms. Without them equal values could move between pages. They stay ascending in a descending sort: on a large table with many equal values, the opposite direction was several times slower.
- The column is written as `t."name"`. SQLite silently reads an unknown `"name"` as a string literal; with the prefix it is an error.
- After an edit the row may move, even to another page, and the cursor stays at its position. Accepted: every dialog names the row, and `matchRow` protects the write.
- There is no index and none is created. With 12 million rows, an unindexed column took about 2 s per page; values in the opposite order of the rowid are the slow case. A running sort cannot be cancelled, but the program can be quit.
- Views and virtual tables have no key to break ties, so equal values come in SQLite's scan order.
- The sort changes only when the rows arrive (section 7). If another program removed the column, the default order is used.

## 15. BLOBs and files (`blob.go`)

- **Size and first bytes only** are held in the grid. The full value is read for one save and dropped again. The limit for storing is 100 MB, because the file is held in memory until the change is confirmed.
- **Empty is not NULL.** The driver stores a non-nil empty slice as an empty BLOB and nil as `NULL`. `readRegular` therefore never returns nil; a test guards this.
- **The open database and its `-wal`, `-shm` and `-journal` files are refused**, as target and as source. Names count even if the file does not exist, because SQLite could take a new `-journal` file for a real one. Reading is refused as well: on Unix, closing any handle of a file drops all locks the process has on it, including SQLite's.
- **Saving** writes a temporary file in the same folder, syncs it and renames it, so an error leaves an existing file as it was. Permission bits are kept, links are followed, and write-protected files are refused although a rename could replace them. Owner, ACLs and hard links are not kept.
- The confirmed path and content are stored apart from the input, so what is written is what was confirmed.
- **Identity:** `matchRow` sees only length and first 8 bytes of a BLOB. A later change by another program beyond that is not noticed. If several rows match, the BLOB is saved only if all are identical.
- Known gaps: a crash while writing can leave a `.sqliteditor-*.tmp` file, and a file created by another program between the last check and the rename is overwritten.

## 16. New tables (`newtable.go`)

- **Form, then SQL.** The form covers the common cases. The generated SQL can be edited for the rest (foreign keys, `CHECK`, `WITHOUT ROWID`), so the form does not have to grow.
- **Checked before it runs.** The driver runs every statement in a text, and a `COMMIT` among them would end the protecting transaction. `checkCreateTable` therefore splits the text like SQLite's tokenizer and passes on a single `CREATE TABLE`. Parameters (`? : @ # $`) are refused because SQLite reads `$x(')` as one token, where the two tokenizers could disagree.
- **Checked after it ran, before the commit.** Schema, attached databases and settings are compared inside the transaction. Anything beyond one new table (with its automatic indexes and `sqlite_sequence`) is rolled back.
- `CREATE TABLE ... AS SELECT` is refused: the copy loses keys, constraints and defaults, and a long `SELECT` cannot be stopped.
- **Names are quoted only if needed**, because SQLite stores the statement as written and the DDL view shows it. Keywords count as needing quotes.
- **Defaults** are always quoted as text in text columns, so `007` and `true` keep their form. SQLite would take a bare word as text without complaint.
- `NOT NULL` is written for key columns, since SQLite otherwise allows `NULL` in them. The exception is a single `INTEGER` key, which is the rowid. A default there is refused because SQLite ignores it.
- `STRICT` is off by default: SQLite before 3.37 cannot open a file that contains such a table.
- **No list refresh after creating.** It can take seconds in a large file. The table is added to the list in memory (`putObject`, also used for views, indexes and triggers), and the usual refresh runs on return from the grid.
- Not detected: a default of the wrong type in a `STRICT` table. Inserts that use it fail later.

## 17. Keys for objects (`objects.go`)

- **One key per action, no menu:** `n` table, `v` view, `i` index, `t` trigger, `e` edit, `x` delete. User decision. An entry below a table counts as that table for `i` and `t`.
- **`d` and `D` both show the DDL.** Before 0.3.0, `d` deleted a row and `D` showed the DDL, one missed Shift apart. Deleting is `x` everywhere. The theme moved from `t` to `c` to free `t` for triggers.
- `e` and `x` refuse tables with a message. In the grid they act on the cell and the row.
- The answer to `i`, `e` or `x` is dropped if another dialog, the filter or the grid is active by then (`movedOn`). With a slow file, a typed `y` could otherwise answer a delete question that had just opened.
- The delete dialog shows the statement and names the triggers that a view takes with it.

## 18. Index form (`newindex.go`)

- It starts in the column list, because choosing columns is the one thing that is always needed. The number in front of a column is its place in the index.
- The name follows the chosen columns until it is typed over.
- Expressions and `COLLATE` are left to the SQL step, for the reason given in section 16.
- The condition is checked for unbalanced brackets, `;`, a leading `WHERE` and a text that is only a comment. Everything else is left to SQLite.

## 19. SQL editor (`sqledit.go`)

- Views and triggers have no form: nearly everything in them is free SQL. The editor opens with a template.
- **An untouched trigger template is refused.** An empty body is an error in SQLite anyway, but the message would not help.
- The text must survive the text area unchanged, as in section 13. `editableSQL` first normalises what SQLite treats as white space outside quotes. A lone CR in a `--` comment becomes a space, because a line break would turn the rest of the comment into SQL.
- A failed or stopped change keeps the text.
- The preview shows what fits on the screen and does not scroll. It is there to check a view, not to browse it; Enter in the list does that.

## 20. Changing views, indexes and triggers (`schemachange.go`, `sqltext.go`)

- **Editing is delete and create in one transaction,** since SQLite has no `ALTER` or `OR REPLACE` for them. The object must still be the one that was opened.
- **After an error nothing may run except the rollback.** An interrupted write makes SQLite end the transaction by itself, and a further statement would be permanent. For the same reason the transaction does not watch the context: `ctx` ends the wait for the lock and single statements, and only `runSchemaChange` commits or rolls back. The commit does not watch it either, so its result is what is reported.
- **Ctrl+C during a change** stops it and quits when the answer has arrived. Quitting at once would leave a half-written file and its journal; the next opening repairs that, but not with `--readonly`. A second Ctrl+C does not wait.
- **One statement only.** In a trigger, the first `END` directly after a `;` ends the statement, because no statement in a body can start with `END`. Control characters and a byte order mark outside quotes are refused: SQLite 3.54.1 skips a vertical tab as white space, the tokenizer here did not, and `;<VT>END; COMMIT` got through until a random test found it.
- **The schema is compared before the commit,** as for new tables. Root pages are ignored, because with `auto_vacuum` deleting an index moves other tables.
- **Views are compiled** with `EXPLAIN SELECT`. SQLite accepts a view on a missing table and fails when it is read.
- **Triggers are checked with `EXPLAIN` of a write that runs them.** That finds missing tables and columns without changing data. If it fails, the write is compiled again without the other triggers and without the new one, inside a savepoint, to find which is at fault. A fault that was there before does not block the change.
- **`UPDATE OF`** with an unknown column is refused: SQLite ignores the name and the trigger never runs. The same goes for a list of generated columns only.
- **The triggers of an edited view are created again** in their order, since `DROP VIEW` deletes them. Renaming a view that has triggers is refused, as they name the old view.
- **Names in double quotes in an index** must be a column, collation, function or type. SQLite takes `"typo"` for a text, and the index would be useless without any error.
- **Dropping or replacing checks other writes too** (`testWrites`): every trigger, and both sides of every foreign key. A trigger may read the view or need the `UNIQUE` index for an upsert, and a foreign key may depend on that index. Otherwise the error would appear later, at an unrelated `INSERT`.
- **Duplicates** that prevent a `UNIQUE` index are looked up for at most 2 seconds, up to 3 examples. SQLite's own error names only the columns.
- **The preview** creates the view, reads up to 20 rows and rolls back, with a limit of 3 seconds that starts after the wait for the lock. It takes the write lock, so it can fail while another program writes. `MATERIALIZED` makes SQLite compute the view once and not once per column expression.

Known limits: `"typo"` in views and triggers is still taken as text, as no check without false errors was found. Views that depend on a changed or deleted view are not checked. If a write failed before the change, a second fault in it is not noticed. Replacing a trigger may change the order in which triggers run; SQLite does not define that order. Views and triggers that use functions or collations of another program are refused. A commit that waits for a reader cannot be stopped, only the 5-second lock limit ends it.

## 21. Testing done for 0.1.0

- `go test ./...`: every storage class, BLOB keys, hidden rowids, STRICT and generated columns, unusual names, stale rows, locks, foreign keys, search, paging, read-only (file unchanged byte for byte), WAL and invalid files.
- The program was driven in an emulated terminal on Linux at 110x26 and 80x20: edit, add, delete, `NULL`, search, DDL and saving, `--readonly`, `--ascii`, a 12-million-row file, and WAL in a folder without write access.
- Cross-compiled for FreeBSD and Windows, but not run there.

## 22. Testing done for 0.2.0

- `go test ./...` covers each new feature: exact round trips of text and BLOBs, refused values, file errors, sorting with paging, search and ties, SQL generation, refused statements (file unchanged byte for byte), read-only, and failed loads.
- In an emulated terminal on Linux at 110x26 and 80x20 (`--ascii`): create a table, add a row, search, sort, edit it as multi-line text, BLOB dialogs, `--readonly` (file unchanged), a BLOB of 100 MB, and sorting a 12-million-row file.
- Cross-compiled for FreeBSD and Windows, but not run there. The review before the release found the DDL and clipboard errors described in sections 10 and 11; they were fixed and tested again. Not tested: Ctrl+V with a real clipboard, a full disk, and a lock by another program while a table is created.

## 23. Testing done for 0.3.0

- `go test ./...` and, before the review fixes, `go test -race ./...`. Covered: refused and stopped changes (file unchanged byte for byte, `auto_vacuum` 0, 1 and 2), changes by another program, view triggers, triggers with errors, foreign keys, duplicates, locks, preview, the forms and the editor. 60,000 generated trigger texts were tried against the one-statement check, and more than 100,000 random statements in the review.
- In an emulated terminal on Linux at 80x24 and 40x10 (`--ascii`): create, preview, edit and delete views, create triggers and indexes, delete triggers, `--readonly` (file unchanged), Esc and Ctrl+C during an index build on 3 million rows, and opening the file after the program was killed there.
- The review before the release found that Ctrl+C left a half-written change, and that a delete question could open over a filter being typed (sections 17 and 20). Both were fixed and tested again.
- Cross-compiled for FreeBSD and Windows, but not run there. Not tested: a second writer in WAL mode, a full disk, power loss, and stopping during the search for duplicates.

## 24. Statistics (`stats.go`)

`p` was requested for both programs as "meaningful statistics". SQLite keeps no usage counters, so the dialog shows what helps to decide about `VACUUM`, `ANALYZE` and unneeded indexes. The part about the database stands below every entry, because one file is one database and a second key was not needed. The program only shows the numbers; running `VACUUM` or `ANALYZE` was not asked for.

Sizes come from `dbstat` with `name = ?`, which visits only the pages of that table or index. Both limits (3 seconds) exist because Esc cannot stop these reads. A value that was not reached is shown as unknown instead of an estimate. Automatic indexes are included although the list hides them, because they use space.

"VACUUM would free" is the freelist. The unused space inside pages is shown per table; `VACUUM` frees a part of it that cannot be known in advance, hence "or more".

## 25. CSV export (`export.go`)

The user wants the export in both programs with the same key (`w`) and the same format. The format was decided for pgeditor ("keep the comma format"): what PostgreSQL's `COPY ... (FORMAT csv, HEADER)` writes. There the server produces it. SQLite has no such command in the library, only in its separate shell program, so `writeCSV` does it here. Go's `encoding/csv` is not used because it cannot write an empty text as `""`, and then `NULL` and an empty text would look the same.

- The conditions and the order come from `searchClause` and `orderClause`, which the pages use too, so the file always matches the screen.
- One query, written row by row: the size is not limited by memory, and the file is a consistent state of the table. The cost is a read lock for the whole export.
- Declared types are removed with `CASE`, as for the pages; otherwise the driver would turn `DATETIME` text into time values and change it.
- Reals keep their decimal point (`1.0`), as on screen. PostgreSQL writes `1`; both read as the same number.
- BLOBs are written like `bytea`. A text that itself begins with `\x` looks the same in the file; the format has no types.
- Text is not checked or changed: invalid UTF-8 in the database is also in the file, and formula characters stay.
- The file is written under a temporary name and renamed (`writeFileWith`). New files get mode 0600, since an export can contain personal data. The open database and its helper files are refused as targets.

## 26. Testing done for 0.4.0

- `go test ./...` and `go test -race ./...`: the values of the dialog for tables, indexes on expressions, automatic indexes, views, free pages, before and after `ANALYZE`; the dialog on every kind of entry with `--readonly` at 40x10 and 80x24 (file unchanged byte for byte, screen size exact).
- CSV export: `NULL`, empty text, quotes, commas, line breaks, dates, reals, BLOBs, views, `--readonly`, search with sorting over several pages, existing files, refused targets, Esc and Ctrl+C during an endless query, screen sizes down to 40x10. The same text and integer data was exported by PostgreSQL 18.7 with pgeditor's options and compared byte for byte, and PostgreSQL read the sqliteditor file back without a difference.
- The size check found that the frame was 2 cells too wide in terminals narrower than 42 columns; fixed.
- In a terminal on Linux at 100x24 and 40x10 (`--ascii --readonly`): the statistics of a table.
- Cross-compiled for Linux, FreeBSD and Windows (amd64); not run on FreeBSD or Windows. Not tested: reaching the time limits on a very large file.
