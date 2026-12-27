# sqliteditor

A small, keyboard-driven terminal UI (TUI) for browsing and editing SQLite tables. It is written in Go with [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite) (no C compiler needed), [Bubble Tea](https://github.com/charmbracelet/bubbletea) and [Lip Gloss](https://github.com/charmbracelet/lipgloss). It is the SQLite sibling of [pgeditor](https://github.com/3pplus/pgeditor) and uses the same layout and keys.

Current version: **0.1.0**

## Features

- Two panes: table list with live filter on the left, data grid on the right.
- Row counts and sizes per table, and the size of the database.
- Edit any cell, set a cell to `NULL`, add rows, and delete rows (with confirmation).
- Shows the real type of every value, and keeps it when you edit.
- `--readonly` mode, enforced by SQLite itself.
- Case-insensitive search across all columns, including umlauts and other non-ASCII letters.
- Views, virtual tables and their shadow tables can be browsed (read-only).
- Shows the DDL with indexes and triggers (`D`) and saves it to a `.sql` file (`w`).
- Dark and light themes, and an ASCII-only mode.

## Install

```sh
go install github.com/3pplus/sqliteditor@latest
```

Or build from source:

```sh
git clone https://github.com/3pplus/sqliteditor.git
cd sqliteditor
go build -o sqliteditor
```

`buildall.sh` cross-compiles for Linux, FreeBSD and Windows (amd64) into `dist/`.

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
| | `D` | Show the DDL |
| | `t` / `z` | Toggle theme / zebra striping |
| | `?` / `q` | Help / quit |
| Table list | Arrows, `j` `k`, PgUp / PgDn, `g` / `G` | Move |
| | Enter, `l` | Open the table |
| | `/` | Filter by name (Esc clears) |
| | `r` | Refresh the list, row counts and sizes |
| Grid | Arrows, `h` `j` `k` `l`, PgUp / PgDn | Move the cell cursor |
| | `g` / `G`, `0` / `$` | First / last row, first / last column |
| | `<` / `>` | Previous / next page (100 rows) |
| | Enter, `e` | Edit the cell (Ctrl+N saves `NULL`) |
| | `a` / `d` | Add / delete a row |
| | `/` | Search all columns |
| | `r` | Reload the page |
| | Esc | Clear the search, then return to the table list |
| DDL | Arrows, PgUp / PgDn, `g` / `G` | Scroll |
| | `w` | Save to a file |

In the table list, `vw` marks a view, `vt` a virtual table and `sh` a shadow table (the storage behind a virtual table).

## Behaviour notes

- **Changes are immediate.** Every edit, insert and delete is committed at once. There is no undo.
- **Changed rows are protected.** An edit or delete only succeeds if the row still has the values shown on screen. If another program changed it, nothing is saved and you are asked to reload. BLOBs are compared by length and first 8 bytes.
- **Types.** SQLite stores a type with each value. Editing a number to text that is not a number is allowed where SQLite allows it, and the status line then reports the type change. SQLite's own conversion rules (column affinity) apply as usual.
- **Columns without a type.** For a new or `NULL` value, input written exactly like a number is stored as a number; `007` stays text.
- **BLOBs** are read-only and shown as size and first 8 bytes. They are not offered when adding a row, so a row in a table with a `NOT NULL` BLOB column without default cannot be added.
- **Multi-line values** and values with tabs or control characters can be viewed (line breaks show as `↵`) but not edited, because the one-line input would damage them.
- **Empty strings.** Empty fields are left out when adding a row. Saving an unchanged empty input on a `NULL` cell changes nothing.
- **Foreign keys are enforced**, although SQLite's default is off. Deleting a row therefore also applies `ON DELETE CASCADE`.
- **Row counts and sizes** have time limits, so that large files open quickly. `?` means the count took too long; a missing size means the same.
- **Locks.** If another program is writing, sqliteditor waits up to 5 seconds and then shows the error. Your input is kept.

## Read-only mode

With `--readonly` SQLite opens the file in read-only mode, so no statement can change it, whatever the interface does. Saving DDL to a separate file still works.

It does not protect the file from other programs; use file permissions for that. A database in WAL mode needs its `-wal` and `-shm` helper files even for reading. SQLite creates them next to the database if they are missing, and opening fails with an explanation if the folder is not writable.

## Limitations

- One statement per action; there are no transactions or undo.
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
| `ddl.go` | DDL view and saving it |
| `database_test.go` | Tests (`go test ./...`) |
| `DESIGN.md` | Design decisions and their reasons |

## License

BSD 2-Clause "Simplified" License. See [LICENSE.md](LICENSE.md).

Everything compiled into the program is permissively licensed (checked for 0.1.0):

| Component | License |
|---|---|
| Bubble Tea, Bubbles, Lip Gloss | MIT |
| modernc.org/sqlite, modernc.org/libc | BSD 3-Clause |
| SQLite | Public domain |
| Indirect dependencies | MIT or BSD 3-Clause |
