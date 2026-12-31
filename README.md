# sqliteditor

A small, keyboard-driven terminal UI (TUI) for browsing and editing SQLite tables. It is written in Go with [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite) (no C compiler needed), [Bubble Tea](https://github.com/charmbracelet/bubbletea) and [Lip Gloss](https://github.com/charmbracelet/lipgloss). It is the SQLite sibling of [pgeditor](https://github.com/3pplus/pgeditor) and uses the same layout and keys.

Current version: **0.4.0**

## Features

- Two panes: table list with live filter on the left, data grid on the right.
- Row counts and sizes per table, and the size of the database.
- Edit any cell, multi-line text included, set a cell to `NULL`, add rows, and delete rows (with confirmation).
- Shows the real type of every value, and keeps it when you edit.
- Sort the whole table by any column.
- Save BLOBs to a file and replace them from a file.
- Create new tables with a form, and check or change the SQL before it runs.
- Create, edit and delete views, indexes and triggers. Each has its own key, and mistakes that SQLite would accept are found before saving.
- Indexes and triggers are listed below their table.
- `--readonly` mode, enforced by SQLite itself.
- Case-insensitive search across all columns, including umlauts and other non-ASCII letters.
- Views, virtual tables and their shadow tables can be browsed (read-only).
- Shows the DDL with indexes and triggers (`d`) and saves it to a `.sql` file (`w`).
- Export a table or view, or the result of a search, to a CSV file (`w`).
- Statistics (`p`): sizes of a table and its indexes, average row size, unused space, and the state of the database file.
- Dark and light themes, and an ASCII-only mode.

## Install

```sh
go install github.com/3pplus/sqliteditor@latest
```

This puts the program into `~/go/bin` (or `$GOBIN`, or `$GOPATH/bin`, if set). If the shell does not find it afterwards, add the directory to your `PATH`:

```sh
export PATH="$PATH:$(go env GOPATH)/bin"
```

Use `@v0.4.0` instead of `@latest` for exactly this version. Or build from source:

```sh
git clone https://github.com/3pplus/sqliteditor.git
cd sqliteditor
go build -o sqliteditor
```

`buildall.sh` cross-compiles for Linux, FreeBSD and Windows (amd64) into `dist/`. It puts the SBOM of each system next to its archive, and the checksums of all files into `SHA256SUMS`.

The SBOMs in `sbom/` (CycloneDX) list all modules in the program with versions, checksums and licenses, one file per system. After changing dependencies or `VERSION`, run `./sbom.sh`, look at `git diff sbom`, and commit; `buildall.sh` stops if they are outdated. `sbom.sh` needs internet access and Go 1.26 or later, because Go downloads the generator [cyclonedx-gomod](https://github.com/CycloneDX/cyclonedx-gomod) (Apache-2.0). It is not part of the program.

## Usage

```sh
sqliteditor app.db
sqliteditor --readonly app.db
```

The file must exist; sqliteditor does not create databases.

| Option | Effect |
|---|---|
| `--readonly` | Open the file read-only; all changes are refused. |
| `--theme auto\|dark\|light` | Colour theme. Default `auto`, or the value of `SQLITEDITOR_THEME`. |
| `--ascii` | Draw borders, markers and key hints with ASCII characters only. |
| `--no-zebra` | Start without zebra striping (toggle at runtime with `z`). |
| `-v`, `--version` | Print the version and exit. |
| `-h`, `--help` | Show usage. |

`auto` asks the terminal for its background colour. Inside tmux or screen that is not possible, so `dark` is used; set `SQLITEDITOR_THEME=light` if you use a light terminal with tmux.

## Key bindings

Press `?` at any time for the full key list.

| Where | Key | Action |
|---|---|---|
| Everywhere | Tab | Switch between the table list and the grid |
| | `d` or `D` | Show the DDL |
| | `p` | Statistics of the table or index, and of the database |
| | `c` / `z` | Toggle colour theme / zebra striping |
| | `?` / `q` | Help / quit |
| Table list | Arrows, `j` `k`, PgUp / PgDn, `g` / `G` | Move |
| | Enter, `l` | Open the table or view; show the SQL of an index or trigger |
| | `/` | Filter by name (Esc clears) |
| | `n` / `v` | New table / new view |
| | `i` / `t` | New index / new trigger on the selected table |
| | `e` / `x` | Edit / delete the selected view, index or trigger |
| | `o` | Hide or show indexes and triggers |
| | `r` | Refresh the list, row counts and sizes |
| Grid | Arrows, `h` `j` `k` `l`, PgUp / PgDn | Move the cell cursor |
| | `g` / `G`, `0` / `$` | First / last row, first / last column |
| | `<` / `>` | Previous / next page (100 rows) |
| | Enter, `e` | Edit the cell (Ctrl+N saves `NULL`), or open the BLOB dialog |
| | `E` | Edit the cell in the multi-line editor |
| | `s` | Sort by the column: ascending, descending, default order |
| | `a` / `x` | Add / delete a row |
| | `/` | Search all columns |
| | `w` | Export all matching rows to a CSV file |
| | `r` | Reload the page |
| | Esc | Clear the search, then return to the table list |
| Multi-line editor | Enter / Ctrl+S | New line / save |
| | Ctrl+N, Ctrl+V | Save `NULL`, paste |
| | Esc | Close; asks first if the text was changed |
| BLOB | `w` | Save to a file |
| | `o` | Replace with the content of a file |
| | Ctrl+N | Set to `NULL` |
| New table | Tab, Shift+Tab | Next / previous field |
| | Ctrl+A / Ctrl+D | Add / remove a column |
| | Ctrl+S | Show the SQL, then create the table |
| | Esc | Back, or close |
| New index | Tab, Shift+Tab, Up, Down | Next / previous field |
| | Space | Add the column to the index, or remove it |
| | Left / Right | Ascending / descending |
| | Ctrl+S | Show the SQL, then create the index |
| SQL editor | Ctrl+S | Check and save |
| | Ctrl+P | Preview the first rows (views only) |
| | Esc | Close; asks first if the text was changed. Stops a change that is running; so does Ctrl+C, which then quits |
| DDL | Arrows, PgUp / PgDn, `g` / `G` | Scroll |
| | `w` | Save to a file |

In the table list, `vw` marks a view, `vt` a virtual table and `sh` a shadow table (the storage behind a virtual table). `ix` and `tr` mark the indexes and triggers of the table above them. Indexes that SQLite creates itself for `UNIQUE` and primary keys are not listed; the constraint is in the DDL of the table.

**Changed in 0.3.0:** `d` used to delete a row and now shows the DDL, like `D`. Rows are deleted with `x`. The theme moved from `t` to `c`.

## Behaviour notes

- **Changes are immediate.** Every edit, insert and delete is committed at once. There is no undo.
- **Changed rows are protected.** An edit or delete only succeeds if the row still has the values shown on screen. If another program changed it, nothing is saved and you are asked to reload. BLOBs are compared by length and first 8 bytes.
- **Types.** SQLite stores a type with each value. Editing a number to text that is not a number is allowed where SQLite allows it, and the status line then reports the type change. SQLite's own conversion rules (column affinity) apply as usual.
- **Columns without a type.** For a new or `NULL` value, input written exactly like a number is stored as a number; `007` stays text.
- **Multi-line text.** Enter opens the multi-line editor if the text has line breaks. Windows and old Mac line endings are kept. Not editable, because the editor would change them: text with tabs, control characters, invalid UTF-8 or mixed line endings, and text over 10,000 lines. Pasted tabs become four spaces, with a message. In the one-line input, pasted line breaks and tabs become single spaces, also with a message; use `E` to keep the lines.
- **Sorting** happens in SQLite over the whole table, not only the page on screen, so numbers sort before text and `NULL` comes first. It works together with search and paging, and is reset when another table is opened. After an edit the row may move to its new place; the cursor stays where it was. On large tables without an index on the column it takes time.
- **BLOBs** are shown as size and first 8 bytes. A file can replace a BLOB up to 100 MB, after a confirmation that shows both sizes. An empty file is stored as an empty BLOB, not `NULL`. The open database and its helper files cannot be chosen. BLOB columns are not offered when adding a row, so a row in a table with a `NOT NULL` BLOB column without default cannot be added.
- **New tables.** The form writes the SQL, and you can change it before it runs, for example to add foreign keys or `CHECK`. Only one `CREATE TABLE` statement is accepted; `CREATE TABLE ... AS SELECT`, temporary and virtual tables are not. `STRICT` is off by default because older programs (SQLite before 3.37) cannot open a file with [STRICT tables](https://www.sqlite.org/stricttables.html).
- **Views, indexes and triggers.** SQLite cannot change them, so editing deletes the old one and creates the new one in one transaction; if anything fails, the old one stays. The triggers of an edited view are kept. Comments inside the statement are kept too, but SQLite does not store those before `CREATE` or after the last word. Nothing is saved if another program changed the object since you opened it.
- **Checks before saving.** SQLite accepts views and triggers that use missing tables or columns, and reports the error only when they are used. For a trigger that means every matching change to the table fails. sqliteditor refuses them at once. It also refuses to change or delete something that a working trigger or foreign key needs; delete that trigger first.
- **Large indexes.** Building an index on a large table takes time and blocks writing by other programs. Esc stops it, and nothing is changed. If the program is killed or its terminal is closed meanwhile, the next normal opening of the file undoes the unfinished change; keep the `-journal` file until then.
- **Defaults in the form:** `now` means the current time in UTC, an expression goes in parentheses, and anything else is a value. In text columns `007` stays text.
- **Empty strings.** Empty fields are left out when adding a row. Saving an unchanged empty input on a `NULL` cell changes nothing.
- **Foreign keys are enforced**, although SQLite's default is off. Deleting a row therefore also applies `ON DELETE CASCADE`.
- **Row counts and sizes** have time limits, so that large files open quickly. `?` means the count took too long; a missing size means the same.
- **Statistics** are read from the file when you press `p`. Counting the rows and measuring the sizes stop after 3 seconds each; what is missing then says so. "Average row size" is the stored data without SQLite's page overhead. The space that `VACUUM` would free counts only pages that are completely empty, so it can be more. sqliteditor does not run `VACUUM` or `ANALYZE` itself. For a view or trigger only the database part is shown.
- **CSV export** writes all rows that match the search, in the order on screen, not only the page. The key and the format are the same as in [pgeditor](https://github.com/3pplus/pgeditor): UTF-8 with a header line, commas and `\n` line ends. `NULL` is an empty field and an empty text is `""`, so PostgreSQL can read the file with `COPY ... FROM ... WITH (FORMAT csv, HEADER)`. Text, dates included, is written as it is stored; BLOBs are hexadecimal (`\x...`). New files can only be read by you (mode `0600`). Esc stops the export and leaves no partial file. While it runs, other programs may have to wait before they can write to the database.
- **CSV in Excel.** With German regional settings Excel expects semicolons. Use Data > From Text/CSV there instead of a double click. Text that begins with `=` is exported unchanged, and Excel may run it as a formula.
- **Locks.** If another program is writing, sqliteditor waits up to 5 seconds and then shows the error. Your input is kept.

## Read-only mode

With `--readonly` SQLite opens the file in read-only mode, so no statement can change it, whatever the interface does. Saving CSV, DDL or a BLOB to a separate file still works; the database and its helper files are refused as targets.

It does not protect the file from other programs; use file permissions for that. A database in WAL mode needs its `-wal` and `-shm` helper files even for reading. SQLite creates them next to the database if they are missing, and opening fails with an explanation if the folder is not writable.

## Limitations

- One statement per action; there are no transactions or undo.
- Tables can be created, but not changed or deleted. Virtual tables cannot be created.
- Views, indexes and triggers are deleted without undo. Other views that use a deleted or changed view are not checked.
- In views and triggers, SQLite takes a misspelled name in double quotes for text. sqliteditor finds this only in indexes.
- Views and triggers that use functions or collations of another program cannot be saved.
- The multi-line editor gets slow with several thousand lines or lines of several hundred thousand characters.
- Paging gets slower deep into very large tables, and search always reads the whole table.
- Tables that need collations or extensions which are not built in cannot be fully read or edited.
- Encrypted databases are not supported.

## Project layout

| File | Purpose |
|---|---|
| `main.go` | Types, model, command-line options and start-up |
| `update.go` | Key handling and state changes |
| `view.go` | Layout, panes, status bars and dialogs |
| `theme.go` | Colour palettes, styles and glyph sets |
| `text.go` | Width-safe text helpers and the dialog overlay |
| `database.go` | Opening files, table overview, paging, search and changes |
| `value.go` | Value types, display text and typed input |
| `sort.go` | Sorting by a column |
| `editor.go` | Shared text area for the multi-line editor and the SQL editors |
| `multiline.go` | Multi-line cell editor |
| `blob.go` | BLOBs to and from files |
| `newtable.go` | Form and SQL check for new tables |
| `export.go` | CSV export |
| `stats.go` | Statistics |
| `ddl.go` | DDL view and saving it |
| `objects.go` | Views, indexes and triggers: list entries, keys, deleting |
| `newindex.go` | Form for a new index |
| `sqledit.go` | SQL editor and preview for views, indexes and triggers |
| `schemachange.go` | Checks a change of a view, index or trigger and runs it |
| `sqltext.go` | Reads the parts of a `CREATE` statement |
| `*_test.go` | Tests (`go test ./...`) |
| `DESIGN.md` | Design decisions and their reasons |
| `sbom/`, `sbom.sh` | SBOMs and the script that creates them |

## License

BSD 2-Clause "Simplified" License. See [LICENSE.md](LICENSE.md).

Everything compiled into the program is permissively licensed (checked for 0.1.0):

| Component | License |
|---|---|
| Bubble Tea, Bubbles, Lip Gloss | MIT |
| modernc.org/sqlite, modernc.org/libc | BSD 3-Clause |
| SQLite | Public domain |
| Indirect dependencies | MIT or BSD 3-Clause |
